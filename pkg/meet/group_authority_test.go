//go:build !windows

package meet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/spf13/cobra"
)

type recordedInvoke struct {
	Agent       string
	ReadOnly    bool
	AllowUnsafe bool
}

type recordedSession struct {
	Agent       string
	Mode        string
	ReadOnly    bool
	AllowUnsafe bool
}

// captureTurnAuthority intercepts invokeTurnChat and startTurnSession so tests
// can inspect the exact ReadOnly and AllowUnsafe options passed on every turn
// path without launching any real vendor binary.
func captureTurnAuthority(t *testing.T, failOnce map[string]bool) (*[]recordedInvoke, *[]recordedSession, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var invokes []recordedInvoke
	var sessions []recordedSession

	oldInvoke := invokeTurnChat
	oldStart := startTurnSession
	oldRunner := apiRunner

	invokeTurnChat = func(_ context.Context, opt chat.Options, _ chat.Runner) (chat.Result, error) {
		mu.Lock()
		invokes = append(invokes, recordedInvoke{
			Agent:       opt.Agent,
			ReadOnly:    opt.ReadOnly,
			AllowUnsafe: opt.AllowUnsafe,
		})
		shouldFail := failOnce[opt.Agent]
		if shouldFail {
			failOnce[opt.Agent] = false
		}
		mu.Unlock()
		if shouldFail {
			return chat.Result{ExitCode: 1}, errors.New("synthetic transient failure")
		}
		return chat.Result{Output: "recorded reply [" + opt.Agent + "]", ExitCode: 0}, nil
	}

	startTurnSession = func(_ context.Context, agent string, opt chat.SessionOptions) (*chat.Session, error) {
		mu.Lock()
		sessions = append(sessions, recordedSession{
			Agent:       agent,
			Mode:        opt.Mode,
			ReadOnly:    opt.ReadOnly,
			AllowUnsafe: opt.AllowUnsafe,
		})
		mu.Unlock()
		// Return a sentinel error so sessionTurn/warmTurn never blocks waiting
		// for a real PTY while still recording the exact SessionOptions passed.
		return nil, errors.New("synthetic session capture")
	}

	// Keep runner non-nil on normal answerPost paths so invokeAgent takes the
	// headless invokeTurnChat path unless a test explicitly exercises sessionTurn
	// or warmTurn.
	apiRunner = func() chat.Runner { return fakeRunner{reply: "unused"} }

	t.Cleanup(func() {
		invokeTurnChat = oldInvoke
		startTurnSession = oldStart
		apiRunner = oldRunner
	})
	return &invokes, &sessions, &mu
}

func assertAllInvokesAuthority(t *testing.T, label string, mu *sync.Mutex, invokes *[]recordedInvoke, startIdx int, wantRO, wantUnsafe bool) int {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	slice := (*invokes)[startIdx:]
	if len(slice) == 0 {
		t.Fatalf("%s: expected at least one invokeTurnChat call, got 0", label)
	}
	for i, rec := range slice {
		if rec.ReadOnly != wantRO || rec.AllowUnsafe != wantUnsafe {
			t.Errorf("%s[%d] (%s): ReadOnly=%v AllowUnsafe=%v, want ReadOnly=%v AllowUnsafe=%v",
				label, i, rec.Agent, rec.ReadOnly, rec.AllowUnsafe, wantRO, wantUnsafe)
		}
	}
	return len(*invokes)
}

func assertAllSessionsAuthority(t *testing.T, label string, mu *sync.Mutex, sessions *[]recordedSession, startIdx int, wantRO, wantUnsafe bool) int {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	slice := (*sessions)[startIdx:]
	if len(slice) == 0 {
		t.Fatalf("%s: expected at least one startTurnSession call, got 0", label)
	}
	for i, rec := range slice {
		if rec.ReadOnly != wantRO || rec.AllowUnsafe != wantUnsafe {
			t.Errorf("%s[%d] (%s mode=%s): ReadOnly=%v AllowUnsafe=%v, want ReadOnly=%v AllowUnsafe=%v",
				label, i, rec.Agent, rec.Mode, rec.ReadOnly, rec.AllowUnsafe, wantRO, wantUnsafe)
		}
	}
	return len(*sessions)
}

// A-244: Each turn in a group created by New message is read-only
// (ReadOnly=true, AllowUnsafe=false), including retries, follow-ups and warm
// or steered turns. The stored kind decides. An unreadable record or unknown
// kind value gives read-only authority. No request or page control can widen it.
func TestGroupTurnReadOnly(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	t.Setenv(ReadOnlyTurnsEnv, "") // host default would otherwise allow unsafe

	failOnce := map[string]bool{fixtureToB: true}
	invokes, sessions, mu := captureTurnAuthority(t, failOnce)
	srv := serveTest(t)

	st := createChatRoomForTest(t, srv, "Group authority check", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	t.Cleanup(func() { dropWarm(st.ID, "") })

	// 1. Initial post (fixtureToA succeeds, fixtureToB fails once so it stays unread for retry).
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]any{
		"text":         "First message to group",
		"read_only":    false,
		"allow_unsafe": true,
		"kind":         "meeting",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)
	invIdx := assertAllInvokesAuthority(t, "initial group post", mu, invokes, 0, true, false)

	// 2. Retry via Dispatch for the failed To addressee keeps read-only.
	if _, err := Dispatch(context.Background(), st.ID); err != nil {
		t.Fatalf("Dispatch retry: %v", err)
	}
	invIdx = assertAllInvokesAuthority(t, "retry via Dispatch", mu, invokes, invIdx, true, false)

	// 3. Follow-up post with widening fields in request body still runs read-only.
	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]any{
		"text":         "Follow-up message",
		"read_only":    false,
		"allow_unsafe": true,
		"yolo":         true,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("follow-up post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)
	invIdx = assertAllInvokesAuthority(t, "follow-up group post", mu, invokes, invIdx, true, false)

	// 4. Stored state.json decides even if an in-memory State copy strips ChatTo/ChatCc.
	mutated := st
	mutated.ChatTo = nil
	mutated.ChatCc = nil
	mutated.Kind = roomKindMeeting
	if _, err := runTurn(context.Background(), &mutated, fixtureToA, "stored kind check", fakeRunner{reply: "x"}); err != nil {
		t.Fatalf("runTurn with mutated copy: %v", err)
	}
	invIdx = assertAllInvokesAuthority(t, "stored kind overrides in-memory state", mu, invokes, invIdx, true, false)

	// 5. Steered and warm turns for the group both run with ReadOnly=true, AllowUnsafe=false.
	// codex-gpt5.4-mini has a steerable launch and native --sandbox read-only protection.
	_, _ = sessionTurn(context.Background(), &st, fixtureToA, "", "steered instr", "q", 5*time.Second, time.Now(), nil)
	sessIdx := assertAllSessionsAuthority(t, "steered group turn", mu, sessions, 0, true, false)

	warmCtx := context.WithValue(context.Background(), roomQuestion{}, true)
	_, _ = sessionTurn(warmCtx, &st, fixtureToA, "", "warm instr", "q", 5*time.Second, time.Now(), nil)
	sessIdx = assertAllSessionsAuthority(t, "warm group turn", mu, sessions, sessIdx, true, false)

	// 6. Unreadable state.json (corrupt JSON) fails closed to read-only.
	corrupt := newTestSession(t)
	dir, err := storeDir(corrupt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ro, unsafe, strict := turnAuthorityFor(corrupt); !ro || unsafe || !strict {
		t.Fatalf("corrupt state.json authority = (%v, %v, %v), want (true, false, true)", ro, unsafe, strict)
	}
	if _, err := runTurn(context.Background(), corrupt, "codex", "corrupt check", fakeRunner{reply: "x"}); err != nil {
		t.Fatalf("runTurn corrupt: %v", err)
	}
	invIdx = assertAllInvokesAuthority(t, "corrupt state.json turn", mu, invokes, invIdx, true, false)

	// 7. Unknown explicit kind in state.json fails closed to read-only.
	unknown := newTestSession(t)
	unknown.Kind = "mystery-room-kind"
	if err := unknown.save(); err != nil {
		t.Fatal(err)
	}
	if ro, unsafe, strict := turnAuthorityFor(unknown); !ro || unsafe || !strict {
		t.Fatalf("unknown kind authority = (%v, %v, %v), want (true, false, true)", ro, unsafe, strict)
	}
	if _, err := runTurn(context.Background(), unknown, "codex", "unknown kind check", fakeRunner{reply: "x"}); err != nil {
		t.Fatalf("runTurn unknown kind: %v", err)
	}
	_ = assertAllInvokesAuthority(t, "unknown kind turn", mu, invokes, invIdx, true, false)
	_ = sessIdx
}

// A-245: Reloading a group preserves its read-only turns.
func TestGroupReloadReadOnly(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	t.Setenv(ReadOnlyTurnsEnv, "")

	invokes, _, mu := captureTurnAuthority(t, nil)

	srv1 := serveTest(t)
	st := createChatRoomForTest(t, srv1, "Reload group", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	resp, raw := doJSON(t, srv1, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "Before reload"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("before reload post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)
	invIdx := assertAllInvokesAuthority(t, "before reload", mu, invokes, 0, true, false)

	// Simulate full reload: drop any warm seats, close server, start a fresh
	// server against the same durable store, reload room state via GET and WS.
	dropWarm(st.ID, "")
	srv1.Close()

	srv2 := serveTest(t)
	resp, raw = doJSON(t, srv2, "GET", "/api/rooms/"+st.ID, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET reloaded room: %d (%s)", resp.StatusCode, raw)
	}
	var reloaded struct {
		State State `json:"state"`
	}
	if err := json.Unmarshal(raw, &reloaded); err != nil {
		t.Fatalf("decode reloaded room: %v (%s)", err, raw)
	}
	if len(reloaded.State.ChatTo) != 2 || len(reloaded.State.ChatCc) != 1 {
		t.Fatalf("reloaded roster lost ChatTo/ChatCc: %+v", reloaded.State)
	}

	conn := dialObserve(t, srv2, st.ID)
	defer conn.Close()
	drainHistory(t, conn)

	resp, raw = doJSON(t, srv2, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "After reload"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("after reload post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &reloaded.State)
	_ = assertAllInvokesAuthority(t, "after reload", mu, invokes, invIdx, true, false)
}

// A-246: Command-line posts to a group keep the same read-only authority.
func TestGroupCommandReadOnly(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	t.Setenv(ReadOnlyTurnsEnv, "")
	t.Setenv(meetDepthEnv, "")

	invokes, _, mu := captureTurnAuthority(t, nil)

	runCmd := func(cmd *cobra.Command, args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&errBuf)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%s %v failed: %v (stderr=%s)", cmd.Name(), args, err, errBuf.String())
		}
		return strings.TrimSpace(out.String())
	}

	raw := runCmd(newOpenCmd(), "--topic", "CLI group", "--chat-to", fixtureToA, "--chat-to", fixtureToB, "--chat-cc", fixtureCc, "--json")
	var st State
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		t.Fatalf("open --json: %v (%s)", err, raw)
	}

	_ = runCmd(newTellCmd(), st.ID, "--json", "--", "First CLI post")
	invIdx := assertAllInvokesAuthority(t, "first CLI tell", mu, invokes, 0, true, false)

	_ = runCmd(newTellCmd(), st.ID, "--json", "--", "Second CLI post")
	_ = assertAllInvokesAuthority(t, "second CLI tell", mu, invokes, invIdx, true, false)
}

// A-248: Explicit meetings and sprint rooms retain their existing authority and
// BASHY_MEET_READONLY still applies. A readable legacy record without a kind is
// an older explicit room and keeps its authority. An unreadable record or
// unknown kind value is read-only. Test both cases.
func TestExplicitRoomAuthorityUnchanged(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)

	invokes, sessions, mu := captureTurnAuthority(t, nil)
	srv := serveTest(t)

	// 1. Explicit meeting created via POST /api/rooms (owner + participants).
	resp, raw := doJSON(t, srv, "POST", "/api/rooms", map[string]any{
		"topic":        "Explicit planning room",
		"owner":        fixtureToB,
		"participants": []string{fixtureToA},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create explicit meeting: %d (%s)", resp.StatusCode, raw)
	}
	var explicit State
	if err := json.Unmarshal(raw, &explicit); err != nil {
		t.Fatalf("decode explicit meeting: %v", err)
	}

	// Default host (BASHY_MEET_READONLY unset): explicit meeting keeps ReadOnly=false, AllowUnsafe=true.
	t.Setenv(ReadOnlyTurnsEnv, "")
	if _, err := runTurn(context.Background(), &explicit, fixtureToA, "explicit default", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("explicit default turn: %v", err)
	}
	invIdx := assertAllInvokesAuthority(t, "explicit meeting default", mu, invokes, 0, false, true)

	_, _ = sessionTurn(context.Background(), &explicit, fixtureToA, "", "steered explicit", "q", 5*time.Second, time.Now(), nil)
	sessIdx := assertAllSessionsAuthority(t, "explicit meeting steered default", mu, sessions, 0, false, true)

	// BASHY_MEET_READONLY=1 still restores read-only for explicit meetings.
	t.Setenv(ReadOnlyTurnsEnv, "1")
	if _, err := runTurn(context.Background(), &explicit, fixtureToA, "explicit host ro", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("explicit host ro turn: %v", err)
	}
	invIdx = assertAllInvokesAuthority(t, "explicit meeting BASHY_MEET_READONLY=1", mu, invokes, invIdx, true, false)

	_, _ = sessionTurn(context.Background(), &explicit, fixtureToA, "", "steered explicit ro", "q", 5*time.Second, time.Now(), nil)
	sessIdx = assertAllSessionsAuthority(t, "explicit meeting steered BASHY_MEET_READONLY=1", mu, sessions, sessIdx, true, false)

	// 2. Sprint room retains existing authority and respects BASHY_MEET_READONLY.
	sprint := &State{
		ID:           "2026-07-08-sprint-1006-abcd",
		Name:         "sprint 1006",
		Topic:        "Sprint 1006",
		Participants: []string{fixtureToA},
		Chair:        fixtureToB,
		DefaultTo:    "conductor:1006",
		Human:        fixtureHuman,
		Initiator:    fixtureHuman,
		Status:       "open",
		Cwd:          t.TempDir(),
		Created:      fixedNow(),
	}
	if err := sprint.save(); err != nil {
		t.Fatal(err)
	}
	t.Setenv(ReadOnlyTurnsEnv, "")
	if _, err := runTurn(context.Background(), sprint, fixtureToA, "sprint default", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("sprint default turn: %v", err)
	}
	invIdx = assertAllInvokesAuthority(t, "sprint room default", mu, invokes, invIdx, false, true)

	t.Setenv(ReadOnlyTurnsEnv, "1")
	if _, err := runTurn(context.Background(), sprint, fixtureToA, "sprint ro", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("sprint ro turn: %v", err)
	}
	invIdx = assertAllInvokesAuthority(t, "sprint room BASHY_MEET_READONLY=1", mu, invokes, invIdx, true, false)

	// 3. Readable legacy record WITHOUT a "kind" field keeps its authority.
	legacyID := "2026-07-08-legacy-explicit-1111"
	legacyDir, err := storeDir(legacyID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyJSON := `{
  "schema": "bashy-meet-v1",
  "id": "` + legacyID + `",
  "topic": "Legacy explicit room",
  "participants": ["` + fixtureToA + `"],
  "secretary": "",
  "human": "` + fixtureHuman + `",
  "status": "open",
  "cwd": "` + t.TempDir() + `",
  "created": "2026-07-08T05:40:00Z",
  "round": 1
}`
	if err := os.WriteFile(filepath.Join(legacyDir, "state.json"), []byte(legacyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	legacy, err := loadState(legacyID)
	if err != nil {
		t.Fatalf("load legacy state: %v", err)
	}
	if legacy.Kind != "" {
		t.Fatalf("legacy state Kind = %q, want empty", legacy.Kind)
	}
	t.Setenv(ReadOnlyTurnsEnv, "")
	if _, err := runTurn(context.Background(), legacy, fixtureToA, "legacy default", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("legacy default turn: %v", err)
	}
	invIdx = assertAllInvokesAuthority(t, "legacy readable record without kind", mu, invokes, invIdx, false, true)

	t.Setenv(ReadOnlyTurnsEnv, "1")
	if _, err := runTurn(context.Background(), legacy, fixtureToA, "legacy ro", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("legacy ro turn: %v", err)
	}
	invIdx = assertAllInvokesAuthority(t, "legacy readable record BASHY_MEET_READONLY=1", mu, invokes, invIdx, true, false)

	// 4. Unreadable record (both corrupt JSON and missing state.json) is read-only even with BASHY_MEET_READONLY unset.
	t.Setenv(ReadOnlyTurnsEnv, "")
	if err := os.WriteFile(filepath.Join(legacyDir, "state.json"), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runTurn(context.Background(), legacy, fixtureToA, "corrupt state", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("corrupt state turn: %v", err)
	}
	invIdx = assertAllInvokesAuthority(t, "unreadable corrupt record", mu, invokes, invIdx, true, false)

	if err := os.Remove(filepath.Join(legacyDir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := runTurn(context.Background(), legacy, fixtureToA, "missing state", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("missing state turn: %v", err)
	}
	invIdx = assertAllInvokesAuthority(t, "unreadable missing record", mu, invokes, invIdx, true, false)

	// 5. Unknown explicit kind value in state.json is read-only even with BASHY_MEET_READONLY unset.
	unknownJSON := `{
  "schema": "bashy-meet-v1",
  "id": "` + legacyID + `",
  "kind": "future-unknown-kind",
  "topic": "Unknown kind room",
  "participants": ["` + fixtureToA + `"],
  "secretary": "",
  "human": "` + fixtureHuman + `",
  "status": "open",
  "cwd": "` + t.TempDir() + `",
  "created": "2026-07-08T05:40:00Z",
  "round": 1
}`
	if err := os.WriteFile(filepath.Join(legacyDir, "state.json"), []byte(unknownJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	unknownState, err := loadState(legacyID)
	if err != nil {
		t.Fatalf("load unknown kind state: %v", err)
	}
	if _, err := runTurn(context.Background(), unknownState, fixtureToA, "unknown kind", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("unknown kind turn: %v", err)
	}
	_ = assertAllInvokesAuthority(t, "unknown explicit kind", mu, invokes, invIdx, true, false)
	_ = sessIdx
}

// writeStandIn creates a small POSIX shell stand-in executable that records
// its argv (one argument per line) and OPENCODE_PERMISSION env var to outDir,
// prints a short reply, and exits 0. Never invokes any real vendor program.
func writeStandIn(t *testing.T, dir, name, outDir string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := `#!/bin/sh
out="` + outDir + `"
mkdir -p "$out"
n=$(ls -1 "$out"/argv.* 2>/dev/null | wc -l | tr -d ' ')
argvf="$out/argv.$n"
envf="$out/env.$n"
: > "$argvf"
headless=0
for a in "$@"; do
  printf '%s\n' "$a" >> "$argvf"
  if [ "$a" = "-p" ] || [ "$a" = "run" ]; then
    headless=1
  fi
done
printf 'OPENCODE_PERMISSION=%s\n' "${OPENCODE_PERMISSION:-}" > "$envf"
if [ "$headless" -eq 0 ]; then
  stty -echo -icanon 2>/dev/null || true
  printf 'ready\n'
  IFS= read -r _line || true
fi
printf 'stand-in reply from %s\n' "` + name + `"
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func readCapturedStandIn(t *testing.T, outDir string) (argv []string, opencodePerm string, count int) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(outDir, "argv.*"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(matches)
	count = len(matches)
	if count == 0 {
		return nil, "", 0
	}
	rawArgs, err := os.ReadFile(matches[count-1])
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSuffix(string(rawArgs), "\n")
	if text != "" {
		argv = strings.Split(text, "\n")
	}
	envPath := strings.Replace(matches[count-1], "argv.", "env.", 1)
	rawEnv, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(rawEnv)), "\n") {
		if v, ok := strings.CutPrefix(line, "OPENCODE_PERMISSION="); ok {
			opencodePerm = v
		}
	}
	return argv, opencodePerm, count
}

func assertNoUnattendedFlags(t *testing.T, label string, spec fleet.ToolUnsafe, argv []string) {
	t.Helper()
	if flag, why, bad := agentlaunch.UnsafeFlag(spec, argv); bad {
		t.Errorf("%s: received unattended flag %q (%s) in argv %q", label, flag, why, argv)
	}
	for _, a := range argv {
		if strings.Contains(a, "acceptEdits") {
			t.Errorf("%s: received acceptEdits in argv %q", label, argv)
		}
	}
}

func readSettingsArgJSON(t *testing.T, argv []string) string {
	t.Helper()
	for i, a := range argv {
		var val string
		switch {
		case a == "--settings" && i+1 < len(argv):
			val = argv[i+1]
		case strings.HasPrefix(a, "--settings="):
			val = strings.TrimPrefix(a, "--settings=")
		default:
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(val), "{") {
			return val
		}
		if b, err := os.ReadFile(val); err == nil {
			return string(b)
		}
		return val
	}
	return ""
}

// A-249: Stand-ins record actual group launch arguments and permission settings.
// Claude receives `--permission-mode plan` and
// `--disallowedTools=Bash,Edit,Write,NotebookEdit` without acceptEdits.
// agy receives `--settings` with permissions denying `write_file(*)` and
// `command(*)`. opencode receives `OPENCODE_PERMISSION={"edit":"deny","bash":"deny"}`.
// None receives an unattended flag. A tool without the required read-only
// protection cannot run the turn.
func TestGroupVendorArguments(t *testing.T) {
	chatRoomEnv(t)
	uncontainedHost(t)
	t.Setenv(ReadOnlyTurnsEnv, "")
	t.Setenv(chat.UnsafeLaunchEnv, "")
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("BASHY_ACP", "0")

	// Short temp root for control sockets on macOS (104-byte unix socket cap).
	shortHome, err := os.MkdirTemp(testTempRoot(), "ga")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortHome) })
	t.Setenv("HOME", shortHome)
	t.Setenv("BASHY_HOME", shortHome)

	binDir := t.TempDir()
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	captureRoot := t.TempDir()
	claudeCap := filepath.Join(captureRoot, "claude")
	agyCap := filepath.Join(captureRoot, "agy")
	opencodeCap := filepath.Join(captureRoot, "opencode")
	unprotectedCap := filepath.Join(captureRoot, "unprotected")
	oneshotCap := filepath.Join(captureRoot, "oneshot")

	claudeBin := writeStandIn(t, binDir, "claude", claudeCap)
	agyBin := writeStandIn(t, binDir, "agy", agyCap)
	opencodeBin := writeStandIn(t, binDir, "opencode", opencodeCap)
	unprotectedBin := writeStandIn(t, binDir, "unprotected", unprotectedCap)
	oneshotBin := writeStandIn(t, binDir, "oneshot", oneshotCap)

	// Point managed tool overrides at our synthetic stand-in executables so NO
	// real vendor binary or managed download is ever touched.
	t.Setenv(fleet.ToolBinaryOverrideEnv("claude"), claudeBin)
	t.Setenv(fleet.ToolBinaryOverrideEnv("agy"), agyBin)
	t.Setenv(fleet.ToolBinaryOverrideEnv("opencode"), opencodeBin)

	cat := fleet.New()

	// Verify embedded agy and opencode carry their read-only settings, and
	// capture baseline tool records so we can verify real launch argv/env.
	agyTool, ok := cat.Tool("agy")
	if !ok {
		t.Fatal("baseline agy tool missing")
	}
	opencodeTool, ok := cat.Tool("opencode")
	if !ok {
		t.Fatal("baseline opencode tool missing")
	}
	claudeTool, ok := cat.Tool("claude")
	if !ok {
		t.Fatal("baseline claude tool missing")
	}

	// Register synthetic unprotected and one-shot tools for refusal checks.
	if err := cat.SaveTool(fleet.Tool{
		Name: "unprotected",
		Kind: fleet.ToolKindCLI,
		CLI: fleet.ToolCLI{
			Binary: unprotectedBin,
			Launch: fleet.ToolLaunch{
				Exec: "unprotected --dangerously-skip-permissions -p {prompt}",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveTool(fleet.Tool{
		Name: "oneshot",
		Kind: fleet.ToolKindCLI,
		CLI: fleet.ToolCLI{
			Binary: oneshotBin,
			Launch: fleet.ToolLaunch{
				Exec:   "oneshot -p {prompt}",
				Unsafe: fleet.ToolUnsafe{OneShot: true},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Build a saved local group chat room directly for real stand-in execution
	// (runner == nil, exercising the full launch pipeline).
	group := &State{
		ID:           "2026-07-08-vendor-args-check-1234",
		Topic:        "Vendor read-only args check",
		Participants: []string{"claude", "agy", "opencode", "unprotected", "oneshot"},
		ChatTo:       []string{"claude", "agy", "opencode"},
		Human:        fixtureHuman,
		Initiator:    fixtureHuman,
		Status:       "open",
		Cwd:          t.TempDir(),
		TurnTimeout:  "15s",
		Created:      fixedNow(),
	}
	if err := group.save(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dropWarm(group.ID, "") })

	// 1. Before Claude's tool record declares read_only_args (if absent in the
	// embedded fleet snapshot), a group turn MUST refuse Claude rather than run
	// it without read-only protection.
	if len(claudeTool.CLI.Launch.Unsafe.ReadOnlyArgs) == 0 {
		if _, err := runTurn(context.Background(), group, "claude", "check without read_only_args", nil); err == nil {
			t.Fatal("claude without read_only_args must be refused on a group turn")
		}
		if _, _, n := readCapturedStandIn(t, claudeCap); n != 0 {
			t.Fatalf("claude stand-in ran %d times without read_only_args, want 0", n)
		}
	}

	// 2. Overlay ONLY the approved read_only_args on synthetic test Claude tool
	// record (production code adds no Claude special-case; fleet data owns it).
	claudeWithRO := claudeTool
	claudeWithRO.CLI.Launch.Unsafe.ReadOnlyArgs = []string{
		"--permission-mode",
		"plan",
		"--disallowedTools=Bash,Edit,Write,NotebookEdit",
	}
	if err := cat.SaveTool(claudeWithRO); err != nil {
		t.Fatal(err)
	}

	// Exercise Claude headless group turn (runner == nil).
	ev, err := runTurn(context.Background(), group, "claude", "check claude args", nil)
	if err != nil || ev.Status != statusOK {
		t.Fatalf("claude group turn: status=%s err=%v ev=%+v", ev.Status, err, ev)
	}
	argv, _, n := readCapturedStandIn(t, claudeCap)
	if n != 1 {
		t.Fatalf("claude stand-in invocations = %d, want 1", n)
	}
	if !hasArgPair(argv, "--permission-mode", "plan") {
		t.Errorf("claude argv missing --permission-mode plan: %q", argv)
	}
	if !slices.Contains(argv, "--disallowedTools=Bash,Edit,Write,NotebookEdit") {
		t.Errorf("claude argv missing --disallowedTools=Bash,Edit,Write,NotebookEdit: %q", argv)
	}
	assertNoUnattendedFlags(t, "claude headless", claudeWithRO.CLI.Launch.Unsafe, argv)

	// Also verify Claude warm/steered group turn (roomQuestion{}=true, runner==nil).
	warmCtx := context.WithValue(context.Background(), roomQuestion{}, true)
	ev, err = runTurn(warmCtx, group, "claude", "check claude warm args", nil)
	if err != nil || ev.Status != statusOK {
		t.Fatalf("claude warm group turn: status=%s err=%v ev=%+v", ev.Status, err, ev)
	}
	argv, _, n = readCapturedStandIn(t, claudeCap)
	if n < 2 {
		t.Fatalf("claude warm stand-in invocations = %d, want >= 2", n)
	}
	if !hasArgPair(argv, "--permission-mode", "plan") {
		t.Errorf("claude warm argv missing --permission-mode plan: %q", argv)
	}
	if !slices.Contains(argv, "--disallowedTools=Bash,Edit,Write,NotebookEdit") {
		t.Errorf("claude warm argv missing --disallowedTools=Bash,Edit,Write,NotebookEdit: %q", argv)
	}
	assertNoUnattendedFlags(t, "claude warm", claudeWithRO.CLI.Launch.Unsafe, argv)

	// 3. Exercise agy group turn using the embedded agy tool's real read_only_args.
	ev, err = runTurn(context.Background(), group, "agy", "check agy args", nil)
	if err != nil || ev.Status != statusOK {
		t.Fatalf("agy group turn: status=%s err=%v ev=%+v", ev.Status, err, ev)
	}
	argv, _, n = readCapturedStandIn(t, agyCap)
	if n != 1 {
		t.Fatalf("agy stand-in invocations = %d, want 1", n)
	}
	settingsJSON := readSettingsArgJSON(t, argv)
	if settingsJSON == "" {
		t.Fatalf("agy argv missing --settings: %q", argv)
	}
	var agySettings struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(settingsJSON), &agySettings); err != nil {
		t.Fatalf("agy --settings is not valid JSON: %v (%s)", err, settingsJSON)
	}
	if !slices.Contains(agySettings.Permissions.Deny, "write_file(*)") || !slices.Contains(agySettings.Permissions.Deny, "command(*)") {
		t.Errorf("agy --settings permissions.deny = %q, want write_file(*) and command(*)", agySettings.Permissions.Deny)
	}
	assertNoUnattendedFlags(t, "agy", agyTool.CLI.Launch.Unsafe, argv)

	// 4. Exercise opencode group turn using the embedded opencode tool's real unsafe.env.
	ev, err = runTurn(context.Background(), group, "opencode", "check opencode env", nil)
	if err != nil || ev.Status != statusOK {
		t.Fatalf("opencode group turn: status=%s err=%v ev=%+v", ev.Status, err, ev)
	}
	argv, perm, n := readCapturedStandIn(t, opencodeCap)
	if n != 1 {
		t.Fatalf("opencode stand-in invocations = %d, want 1", n)
	}
	const wantPerm = `{"edit":"deny","bash":"deny"}`
	if perm != wantPerm {
		t.Errorf("opencode OPENCODE_PERMISSION = %q, want %q", perm, wantPerm)
	}
	assertNoUnattendedFlags(t, "opencode", opencodeTool.CLI.Launch.Unsafe, argv)

	// 5. Even with BASHY_ALLOW_UNSAFE_AGENT_LAUNCH=1 set on the host, a group
	// turn still enforces read-only flags and strips unattended flags.
	t.Setenv(chat.UnsafeLaunchEnv, "1")
	ev, err = runTurn(context.Background(), group, "claude", "check claude under unsafe env", nil)
	if err != nil || ev.Status != statusOK {
		t.Fatalf("claude group turn under unsafe env: status=%s err=%v ev=%+v", ev.Status, err, ev)
	}
	argv, _, _ = readCapturedStandIn(t, claudeCap)
	if !hasArgPair(argv, "--permission-mode", "plan") || !slices.Contains(argv, "--disallowedTools=Bash,Edit,Write,NotebookEdit") {
		t.Errorf("claude argv under unsafe env missing read-only args: %q", argv)
	}
	assertNoUnattendedFlags(t, "claude under unsafe env", claudeWithRO.CLI.Launch.Unsafe, argv)
	t.Setenv(chat.UnsafeLaunchEnv, "")

	// 6. A tool without required read-only protection cannot run the turn.
	if _, err := runTurn(context.Background(), group, "unprotected", "must refuse", nil); err == nil {
		t.Fatal("unprotected tool must be refused on a group turn")
	}
	if _, _, n := readCapturedStandIn(t, unprotectedCap); n != 0 {
		t.Fatalf("unprotected stand-in ran %d times, want 0", n)
	}

	// 7. A one-shot-unsafe tool (unsafe.one_shot=true) cannot run the turn.
	if _, err := runTurn(context.Background(), group, "oneshot", "must refuse oneshot", nil); err == nil {
		t.Fatal("one_shot tool must be refused on a group turn")
	}
	if _, _, n := readCapturedStandIn(t, oneshotCap); n != 0 {
		t.Fatalf("oneshot stand-in ran %d times, want 0", n)
	}
}
