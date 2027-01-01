package teamrun

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/room"
)

// The ledger holds one private file for each running session. A session that
// leaves in order takes its file with it, so a file without its process is a
// session that was cut off: a crash, a kill, an empty battery.

// SessionEnv names the running session to the commands its agent runs.
const SessionEnv = "BASHY_TEAM_SESSION"

// lostFor bounds how old a cut-off session may be to come back.
const lostFor = 7 * 24 * time.Hour

func ledgerDir() (string, error) {
	path, err := Path()
	return filepath.Join(filepath.Dir(path), "sessions"), err
}

func ledgerKey(a Agent) string {
	sum := sha256.Sum256([]byte(a.ID + "\x00" + a.Start))
	return hex.EncodeToString(sum[:8])
}

func validKey(key string) bool {
	b, err := hex.DecodeString(key)
	return err == nil && len(b) == 8
}

// Track records a session at its start and returns the value of SessionEnv.
func Track(a Agent) (string, error) {
	if a.Start == "" {
		a.Start, _ = room.PIDStart(a.PID)
	}
	dir, err := ledgerDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	b, err := json.Marshal(a)
	if err != nil {
		return "", err
	}
	key := ledgerKey(a)
	_ = os.Remove(filepath.Join(dir, key+".conversation"))
	return key + ":" + a.Tool, writeWhole(filepath.Join(dir, key+".json"), b)
}

// Untrack forgets a session that left in order.
func Untrack(session string) {
	key, _, _ := strings.Cut(session, ":")
	if dir, err := ledgerDir(); err == nil && validKey(key) {
		_ = os.Remove(filepath.Join(dir, key+".json"))
		_ = os.Remove(filepath.Join(dir, key+".conversation"))
	}
}

// conversationEnv is where a tool tells its commands the running conversation.
// The tool is asked by name: an agent started by another one can see both.
var conversationEnv = map[string][]string{
	"claude": {"CLAUDE_CODE_SESSION_ID"},
	"codex":  {"CODEX_THREAD_ID", "CODEX_SESSION_ID"},
}

func Conversation(tool string, getenv func(string) string) string {
	for _, name := range conversationEnv[tool] {
		if id := strings.TrimSpace(getenv(name)); id != "" {
			return id
		}
	}
	return ""
}

// NoteConversation keeps the conversation of the session this command runs in.
// Every bashy command passes here, so it writes only when the id changed.
func NoteConversation(getenv func(string) string) {
	key, tool, ok := strings.Cut(getenv(SessionEnv), ":")
	if !ok || !validKey(key) {
		return
	}
	dir, err := ledgerDir()
	if err != nil {
		return
	}
	file := filepath.Join(dir, key+".json")
	st, err := os.Stat(file)
	if err != nil {
		return // not a session of this computer's ledger
	}
	if time.Since(st.ModTime()) > time.Hour {
		_ = os.Chtimes(file, time.Now(), time.Now()) // a sign of life
	}
	id := Conversation(tool, getenv)
	if id == "" || len(id) > 128 {
		return
	}
	path := filepath.Join(dir, key+".conversation")
	if old, err := os.ReadFile(path); err == nil && string(old) == id {
		return
	}
	_ = writeWhole(path, []byte(id))
}

// KeepConversation records what a start loaded into a session, which can be
// cut off again before its agent runs any command.
func KeepConversation(id string, pid int, conversation string) error {
	all, err := Tracked()
	if err != nil {
		return err
	}
	dir, err := ledgerDir()
	if err != nil {
		return err
	}
	for _, a := range all {
		if a.ID == id && a.PID == pid {
			return writeWhole(filepath.Join(dir, ledgerKey(a)+".conversation"), []byte(conversation))
		}
	}
	return nil
}

// Tracked lists the recorded sessions, running or not.
func Tracked() ([]Agent, error) {
	dir, err := ledgerDir()
	if err != nil {
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	var out []Agent
	var bad error
	for _, f := range files {
		b, err := os.ReadFile(f)
		if errors.Is(err, os.ErrNotExist) {
			continue // it just left
		}
		var a Agent
		if err != nil {
			bad = errors.Join(bad, err)
			continue
		}
		if json.Unmarshal(b, &a) != nil {
			_ = os.Rename(f, f+".damaged") // one bad file must not hide the others
			continue
		}
		if st, err := os.Stat(f); err == nil {
			a.seen = st.ModTime()
		}
		if c, err := os.ReadFile(strings.TrimSuffix(f, ".json") + ".conversation"); err == nil {
			a.Conversation = string(c)
		}
		out = append(out, a)
	}
	return out, bad
}

// Forget drops the record of a session that was ended or brought back.
func Forget(a Agent) { Untrack(ledgerKey(a)) }

// Lost lists the sessions that were cut off.
func Lost(now time.Time) ([]Agent, error) { return lost(now, true) }

// PeekLost is the read-only inventory for a named command.
func PeekLost(now time.Time) ([]Agent, error) { return lost(now, false) }
func lost(now time.Time, maintain bool) ([]Agent, error) {
	all, err := Tracked()
	var out []Agent
	for _, a := range all {
		if start, ok := room.PIDStart(a.PID); room.PidAlive(a.PID) && ok && start == a.Start {
			if dir, err := ledgerDir(); maintain && err == nil {
				_ = os.Chtimes(filepath.Join(dir, ledgerKey(a)+".json"), now, now)
			}
			continue
		}
		if now.Sub(a.seen) > lostFor {
			if maintain {
				Forget(a)
			}
			continue
		}
		a.State, a.Why = Killed, "its session was cut off"
		if a.Note == "" {
			a.Note = "(written by bashy, not by the agent) the session ended without a note; look at what is uncommitted before you go on"
		}
		out = append(out, a)
	}
	return out, err
}

// ReportedConversation returns only what a command in this launch observed.
// Track clears the sidecar before starting the tool.
func ReportedConversation(session string) (string, error) {
	key, _, ok := strings.Cut(session, ":")
	if !ok || !validKey(key) {
		return "", errors.New("missing launch record")
	}
	dir, err := ledgerDir()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(dir, key+".conversation"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}
