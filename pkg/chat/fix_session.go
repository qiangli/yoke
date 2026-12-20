package chat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/qiangli/yoke/pkg/execlog"
	"github.com/qiangli/yoke/pkg/feedback"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/policy/audit"
	"github.com/qiangli/yoke/pkg/redact"
	"github.com/qiangli/yoke/pkg/secrets"
	"golang.org/x/term"
	"runtime"
)

// fixSession belongs to the interactive CLI. Programmatic Interact callers
// retain control over their own failure policy.
type fixSession struct {
	agent, id, unique, screen    string
	launch                       Launch
	start                        time.Time
	started, attached, completed bool
}

func newFixSession(agent string) *fixSession {
	id := uuid.NewString()
	return &fixSession{agent: agent, id: id, unique: id, start: time.Now()}
}

// Terminal frontends can supply a stable identity even when stdio is redirected.
func fixTerminal() string {
	for _, key := range []string{"TMUX_PANE", "TERM_SESSION_ID", "WT_SESSION", "SSH_TTY", "TTY"} {
		if v := os.Getenv(key); v != "" {
			return v
		}
	}
	// The chat library also runs in standalone adapters, where command
	// packages (including tty) cannot be linked for registration.
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return ""
	}
	if runtime.GOOS == "windows" {
		return "CON"
	}
	info, err := os.Stdin.Stat()
	if err != nil {
		return ""
	}
	if path, err := os.Readlink("/proc/self/fd/0"); err == nil {
		if dev, err := os.Stat(path); err == nil && os.SameFile(info, dev) {
			return path
		}
	}
	for _, dir := range []string{"/dev/pts", "/dev"} {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			if dev, err := entry.Info(); err == nil && os.SameFile(info, dev) {
				return filepath.Join(dir, entry.Name())
			}
		}
	}
	return ""
}

// FixEvidence is the session snapshot passed to a fixer, including over stdin
// when the host cannot persist it.
type FixEvidence struct {
	Binding string `json:"binding"`
	Report  string `json:"report"`
}

func fixRecordName(id string) string { return "session-" + shortHash(id) + ".json" }
func lastFixName() string {
	if terminal := fixTerminal(); terminal != "" {
		return "terminal-" + shortHash(terminal) + ".json"
	}
	return ""
}

// ReadFixSession returns the redacted evidence captured when the session ended.
// An empty ID selects this terminal's most recently ended session.
func ReadFixSession(id string) (binding, report string, err error) {
	name := fixRecordName(id)
	if id == "" {
		name = lastFixName()
		if name == "" {
			return "", "", fmt.Errorf("fix: no terminal attached; use bashy fix --session ID or bashy fix --file PATH")
		}
	}
	path, err := bashyPath("sessions", "fix", name)
	if err != nil {
		return "", "", err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", fmt.Errorf("fix: session evidence unavailable: %w; use bashy fix --file PATH with captured evidence", err)
	}
	var ev FixEvidence
	err = json.Unmarshal(b, &ev)
	return ev.Binding, ev.Report, err
}

func writeFixRecord(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".fix-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

// Match declared structured boundaries and the elapsed-time footer in a
// native screen. Neither a prompt nor a line of error text proves a turn.
var turnFooter = regexp.MustCompile(`(?im)^[[:space:]─✻]*(?:worked|churned|cooked|baked|brewed|simmered) for [0-9]+(?:\.[0-9]+)?[hms]\b`)

func completedFixTurn(path string, done fleet.EventsDone, screen bool) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := reader.ReadSlice('\n')
		if fleet.MatchEvent(done, line) || (screen && turnFooter.MatchString(SanitizeTurn(promptRow.ReplaceAllString(string(line), "\n")))) {
			return true
		}
		if err != nil && err != bufio.ErrBufferFull {
			return false
		}
	}
}

var credentialLine = regexp.MustCompile(`(?i)(?:\b(?:bearer|basic)\s|(?:password|token|secret|api[_-]?key|authorization|credential)["']?\s*[:=])`)

// SanitizeFixEvidence keeps diagnostic detail while applying the feedback
// vocabulary to lines carrying credentials, including low-entropy values.
func SanitizeFixEvidence(raw string) string {
	lines := strings.Split(secrets.RedactKnownValues(execlog.MaskSecrets(SanitizeTurn(raw))), "\n")
	for i, line := range lines {
		if credentialLine.MatchString(line) {
			_, _, lines[i] = feedback.Redact("fix", nil, line)
		}
	}
	return redact.FromHost().String(strings.Join(lines, "\n"))
}

// Only surface the SQLite diagnostic, never the log's stack or request data.
var openCodeDBError = regexp.MustCompile(`(?m)^timestamp=(\S+) level=ERROR [^\n]*?error="(SQLiteError: [^"\\\r\n]{1,256})"`)

func (s *fixSession) capture(logPath, events string) {
	tool, _ := newCatalog().Tool(s.launch.ToolName)
	done := tool.CLI.Launch.EventsDone
	if !done.Declared() {
		done = fleet.EventsDone{Values: []string{EventTurnEnd}}
	}
	s.completed = completedFixTurn(events, done, false) || completedFixTurn(logPath, done, true)
	_, _, s.screen, _ = readFileTail(logPath, 8192)
	if s.launch.ToolName == "opencode" && s.launch.ManagedTool != nil && strings.Contains(s.screen, "Unexpected server error") {
		for _, kv := range s.launch.Env {
			if data, ok := strings.CutPrefix(kv, "XDG_DATA_HOME="); ok && filepath.IsAbs(data) {
				_, _, tail, _ := readFileTail(filepath.Join(data, "opencode", "log", "opencode.log"), 64<<10)
				for _, match := range openCodeDBError.FindAllStringSubmatch(tail, -1) {
					if at, err := time.Parse(time.RFC3339Nano, match[1]); err == nil && !at.Before(s.start) && !at.After(time.Now()) {
						s.screen += "\n" + match[2]
						break
					}
				}
			}
		}
	}
}

func fixObservation(ctx context.Context, self string, args ...string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, self, args...).CombinedOutput()
	if len(b) > 8192 {
		b = append(b[:8192], []byte("\n[output truncated]")...)
	}
	if err != nil {
		return fmt.Sprintf("unavailable (%v) %s", err, b)
	}
	return string(b)
}

func (s *fixSession) finish(ctx context.Context, exit int, cause error, status io.Writer) {
	if exit == 0 && s.completed {
		return
	}
	end := time.Now()
	l := s.launch
	binding := l.Binding()
	if binding == "" {
		binding = l.ToolName
	}
	if binding == "" {
		binding = s.agent
	}
	tool, _ := newCatalog().Tool(l.ToolName)
	reason := ""
	if cause != nil {
		reason = cause.Error()
	}
	if exit != 0 {
		// A TUI may clear its alternate screen on exit. Show the last
		// diagnostic before repair output, without replaying the conversation.
		lines := strings.Split(SanitizeFixEvidence(s.screen), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if isErrorLine(lines[i]) {
				fmt.Fprintf(status, "chat: %s exited with status %d\n%s\n", l.ToolName, exit, lines[i])
				break
			}
		}
		feedback.Capture(status, "chat "+l.ToolName, []string{"-i"}, exit, "self-heal", reason+" "+s.screen)
	}
	self, err := agentShellLauncher()
	if err != nil {
		fmt.Fprintf(status, "chat: cannot find bashy for session evidence: %v\n", err)
	}
	failedCommands := make(chan string, 1)
	go func() {
		failedCommands <- fixObservation(ctx, self, "otel", "failed", "--since", end.Sub(s.start).String())
	}()
	host := fixObservation(ctx, self, "resources", "system", "--json")
	failed := <-failedCommands
	pin := "unmanaged"
	if tool.CLI.Managed != nil {
		pin = tool.CLI.Managed.Version
	}
	_, override := fleet.ManagedOverride(tool, os.Getenv)
	argv, _ := audit.Redact(append([]string{l.Tool}, l.Args...))
	if l.Tool == "" {
		argv = []string{"bashy", "chat", "-i", "--agent", s.agent}
	}
	report := fmt.Sprintf("Session %s (%s to %s)\nTool: %s\nBinding: %s\nLaunch: %q\nPin: %s (catalog ring %s); binary override: %t\nExit status: %d\n%s\nLast screen:\n%s\nHost at session end:\n%s\nFailed commands:\n%s",
		s.id, s.start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano), l.ToolName, binding, argv, pin, tool.Ring, override, exit, reason, s.screen, host, failed)
	ev := FixEvidence{binding, SanitizeFixEvidence(report)}
	data, _ := json.Marshal(ev)
	dir, err := bashyDir("sessions", "fix")
	if err == nil {
		err = writeFixRecord(dir, fixRecordName(s.id), data)
	}
	// The PTY reports signals as 128 + signal. Leave interrupted sessions
	// available for manual repair without starting another agent.
	automatic := exit != 0 && exit != 129 && exit != 130 && exit != 143 && !strings.EqualFold(os.Getenv("BASHY_FIX"), "off")
	args := []string{"fix", "--session", s.id}
	var stdin io.Reader
	if err != nil {
		fmt.Fprintf(status, "chat: cannot save session evidence: %v\n", err)
		if !automatic {
			fmt.Fprintln(status, ev.Report)
			fmt.Fprintln(status, "Use bashy fix --file PATH with this evidence.")
			return
		}
		// A full disk can cause both the vendor failure and the failed write.
		args = []string{"fix", "--file", "-"}
		stdin = bytes.NewReader(data)
	} else if name := lastFixName(); name != "" {
		if err := writeFixRecord(dir, name, data); err != nil {
			fmt.Fprintf(status, "chat: cannot save terminal's last session: %v\n", err)
		}
	}
	if !automatic {
		fmt.Fprintln(status, "Session evidence: bashy", strings.Join(args, " "))
		return
	}
	fmt.Fprintln(status, "Requesting a repair with bashy", strings.Join(args, " "))
	cmd := exec.CommandContext(ctx, self, args...)
	cmd.Stdin = stdin
	cmd.Stdout = status
	cmd.Stderr = status
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(status, "chat: repair failed: %v\n", err)
		if stdin != nil {
			fmt.Fprintln(status, ev.Report)
			fmt.Fprintln(status, "Retry with bashy fix --file PATH and this evidence.")
		} else {
			fmt.Fprintln(status, "Retry with bashy", strings.Join(args, " "))
		}
	}
}
