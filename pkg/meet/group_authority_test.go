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
	"github.com/qiangli/yoke/pkg/room"
	"github.com/spf13/cobra"
)

type recordedInvoke struct {
	Agent       string
	ReadOnly    bool
	AllowUnsafe bool
	NoTrust     bool
	PTY         bool
	CtlSock     string
	Cwd         string
	Files       []string
	Context     []string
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
			NoTrust:     opt.NoTrust,
			PTY:         opt.PTY,
			CtlSock:     opt.CtlSock,
			Cwd:         opt.Cwd,
			Files:       append([]string(nil), opt.Files...),
			Context:     append([]string(nil), opt.Context...),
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

func assertAllInvokesGroupOneShot(t *testing.T, label string, mu *sync.Mutex, invokes *[]recordedInvoke, startIdx int, roomID string) int {
	t.Helper()
	wantDir, err := groupWorkDir(roomID)
	if err != nil {
		t.Fatalf("%s: groupWorkDir(%q): %v", label, roomID, err)
	}
	mu.Lock()
	defer mu.Unlock()
	slice := (*invokes)[startIdx:]
	if len(slice) == 0 {
		t.Fatalf("%s: expected at least one invokeTurnChat call, got 0", label)
	}
	for i, rec := range slice {
		if !rec.ReadOnly || rec.AllowUnsafe {
			t.Errorf("%s[%d] (%s): ReadOnly=%v AllowUnsafe=%v, want ReadOnly=true AllowUnsafe=false",
				label, i, rec.Agent, rec.ReadOnly, rec.AllowUnsafe)
		}
		if !rec.NoTrust || rec.PTY || rec.CtlSock != "" {
			t.Errorf("%s[%d] (%s): NoTrust=%v PTY=%v CtlSock=%q, want NoTrust=true PTY=false CtlSock=\"\"",
				label, i, rec.Agent, rec.NoTrust, rec.PTY, rec.CtlSock)
		}
		if !sameRepoDir(rec.Cwd, wantDir) {
			t.Errorf("%s[%d] (%s): Cwd=%q, want private work dir %q", label, i, rec.Agent, rec.Cwd, wantDir)
		}
		if len(rec.Files) != 0 {
			t.Errorf("%s[%d] (%s): Files=%q, want empty (conversation context only)", label, i, rec.Agent, rec.Files)
		}
	}
	return len(*invokes)
}

func assertZeroSessions(t *testing.T, label string, mu *sync.Mutex, sessions *[]recordedSession) {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	if len(*sessions) != 0 {
		t.Fatalf("%s: expected 0 startTurnSession calls (one-shot only), got %d: %+v", label, len(*sessions), *sessions)
	}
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
// (ReadOnly=true, AllowUnsafe=false), including retries and follow-ups. No
// group turn is warm or steered. The stored kind decides. An unreadable record
// or unknown kind value gives read-only authority. No request or page control
// can widen it.
func TestGroupTurnReadOnly(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	t.Setenv(ReadOnlyTurnsEnv, "") // host default would otherwise allow unsafe

	failOnce := map[string]bool{fixtureToB: true}
	invokes, sessions, mu := captureTurnAuthority(t, failOnce)
	srv := serveTest(t)

	st := createChatRoomForTest(t, srv, "Group authority check", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	t.Cleanup(func() { dropWarm(st.ID, "") })
	if st.Kind != roomKindChat {
		t.Fatalf("created group Kind = %q, want %q", st.Kind, roomKindChat)
	}
	stDir, err := storeDir(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	rawStateBytes, err := os.ReadFile(filepath.Join(stDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var savedHeader map[string]any
	if err := json.Unmarshal(rawStateBytes, &savedHeader); err != nil {
		t.Fatalf("decode saved state.json: %v", err)
	}
	if savedHeader["kind"] != roomKindChat {
		t.Fatalf("saved state.json kind = %v, want %q", savedHeader["kind"], roomKindChat)
	}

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
	invIdx := assertAllInvokesGroupOneShot(t, "initial group post", mu, invokes, 0, st.ID)
	assertZeroSessions(t, "initial group post", mu, sessions)

	// 2. Retry via Dispatch for the failed To addressee keeps read-only one-shot.
	if _, err := Dispatch(context.Background(), st.ID); err != nil {
		t.Fatalf("Dispatch retry: %v", err)
	}
	invIdx = assertAllInvokesGroupOneShot(t, "retry via Dispatch", mu, invokes, invIdx, st.ID)
	assertZeroSessions(t, "retry via Dispatch", mu, sessions)

	// 3. Follow-up post with widening fields in request body still runs read-only one-shot.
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
	invIdx = assertAllInvokesGroupOneShot(t, "follow-up group post", mu, invokes, invIdx, st.ID)
	assertZeroSessions(t, "follow-up group post", mu, sessions)

	// 4. Stored state.json decides even if an in-memory State copy strips ChatTo/ChatCc.
	mutated := st
	mutated.ChatTo = nil
	mutated.ChatCc = nil
	mutated.Kind = roomKindMeeting
	mutated.Steerable = true
	if _, err := runTurn(context.Background(), &mutated, fixtureToA, "stored kind check", fakeRunner{reply: "x"}); err != nil {
		t.Fatalf("runTurn with mutated copy: %v", err)
	}
	invIdx = assertAllInvokesGroupOneShot(t, "stored kind overrides in-memory state", mu, invokes, invIdx, st.ID)
	assertZeroSessions(t, "mutated copy", mu, sessions)

	// 5. Even with roomQuestion{} and Steerable=true and runner==nil, invokeAgent
	// takes the one-shot path (never warm/steered), and direct sessionTurn / warmTurn
	// calls refuse group rooms without calling startTurnSession.
	warmCtx := context.WithValue(context.Background(), roomQuestion{}, true)
	steerableGroup := st
	steerableGroup.Steerable = true
	if _, err := runTurn(warmCtx, &steerableGroup, fixtureToA, "forced one-shot check", nil); err != nil {
		t.Fatalf("runTurn with roomQuestion+Steerable: %v", err)
	}
	invIdx = assertAllInvokesGroupOneShot(t, "group roomQuestion+Steerable takes one-shot", mu, invokes, invIdx, st.ID)
	assertZeroSessions(t, "group roomQuestion+Steerable", mu, sessions)

	if _, err := sessionTurn(context.Background(), &st, fixtureToA, "", "steered instr", "q", 5*time.Second, time.Now(), nil); !errors.Is(err, errGroupRequiresOneShot) {
		t.Fatalf("direct sessionTurn on group: err=%v, want errGroupRequiresOneShot", err)
	}
	if _, err := sessionTurn(warmCtx, &st, fixtureToA, "", "warm instr", "q", 5*time.Second, time.Now(), nil); !errors.Is(err, errGroupRequiresOneShot) {
		t.Fatalf("direct warm sessionTurn on group: err=%v, want errGroupRequiresOneShot", err)
	}
	assertZeroSessions(t, "refused direct sessionTurn/warmTurn", mu, sessions)

	// 6. Unreadable state.json (corrupt JSON) fails closed to read-only one-shot.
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
	invIdx = assertAllInvokesGroupOneShot(t, "corrupt state.json turn", mu, invokes, invIdx, corrupt.ID)

	// 7. Unknown explicit kind in state.json fails closed to read-only one-shot.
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
	invIdx = assertAllInvokesGroupOneShot(t, "unknown kind turn", mu, invokes, invIdx, unknown.ID)
	assertZeroSessions(t, "all group turns one-shot", mu, sessions)

	// 8. Legacy resave regression (M1 / A-244): an older writer re-saves state.json
	// without kind, chat_to, or chat_cc, leaving stored cwd under $BASHY_HOME/meet-work.
	// The room must remain read-only one-shot (no steer, no warm, no liveSeat steer).
	legacyGroup := createChatRoomForTest(t, srv, "Legacy resaved group", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	t.Cleanup(func() { dropWarm(legacyGroup.ID, "") })
	lgDir, err := storeDir(legacyGroup.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldSaveBytes, err := json.Marshal(map[string]any{
		"schema":       "bashy-meet-v1",
		"id":           legacyGroup.ID,
		"topic":        legacyGroup.Topic,
		"participants": []string{fixtureToA, "agy"},
		"secretary":    "",
		"human":        fixtureHuman,
		"initiator":    fixtureHuman,
		"status":       "open",
		"cwd":          legacyGroup.Cwd,
		"steerable":    true,
		"turn_timeout": "15s",
		"created":      "2026-07-08T05:40:00Z",
		"round":        1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lgDir, "state.json"), oldSaveBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	reloadedLegacy, err := loadState(legacyGroup.ID)
	if err != nil {
		t.Fatalf("load legacy resaved group: %v", err)
	}
	if reloadedLegacy.Kind != "" || len(reloadedLegacy.ChatTo) != 0 || len(reloadedLegacy.ChatCc) != 0 {
		t.Fatalf("legacy resaved group retained markers unexpectedly: Kind=%q ChatTo=%v ChatCc=%v",
			reloadedLegacy.Kind, reloadedLegacy.ChatTo, reloadedLegacy.ChatCc)
	}
	if ro, unsafe, strict := turnAuthorityFor(reloadedLegacy); !ro || unsafe || !strict {
		t.Fatalf("legacy meet-work Cwd authority = (%v, %v, %v), want (true, false, true)", ro, unsafe, strict)
	}
	if _, err := runTurn(warmCtx, reloadedLegacy, fixtureToA, "legacy meet-work one-shot", nil); err != nil {
		t.Fatalf("runTurn legacy meet-work group: %v", err)
	}
	invIdx = assertAllInvokesGroupOneShot(t, "legacy meet-work Cwd runTurn", mu, invokes, invIdx, reloadedLegacy.ID)
	assertZeroSessions(t, "legacy meet-work Cwd runTurn", mu, sessions)

	// Even when a live interactive seat is registered for the participant,
	// answerAddress must not steer into it or start a warm session.
	liveCard := room.Card{
		ID:     room.AgentClaimID(fixtureToA),
		Member: fixtureToA,
		Nick:   fixtureToA,
		Tool:   "codex",
		Mode:   "interactive",
		PID:    os.Getpid(),
	}
	if err := room.Join(liveCard); err != nil {
		t.Fatalf("room.Join liveCard: %v", err)
	}
	ev, err := answerAddress(context.Background(), reloadedLegacy, fixtureToA, "legacy liveSeat check", func() chat.Runner { return nil })
	room.Leave(liveCard.ID)
	if err != nil {
		t.Fatalf("answerAddress legacy meet-work group: %v", err)
	}
	if ev.Kind != "turn" {
		t.Fatalf("answerAddress legacy meet-work event Kind = %q (%q), want one-shot turn (never liveSeat steer note)", ev.Kind, ev.Text)
	}
	_ = assertAllInvokesGroupOneShot(t, "legacy meet-work Cwd answerAddress", mu, invokes, invIdx, reloadedLegacy.ID)
	assertZeroSessions(t, "legacy meet-work Cwd answerAddress", mu, sessions)

	if _, err := sessionTurn(context.Background(), reloadedLegacy, fixtureToA, "", "steered", "q", 5*time.Second, time.Now(), nil); !errors.Is(err, errGroupRequiresOneShot) {
		t.Fatalf("direct sessionTurn on legacy meet-work group: err=%v, want errGroupRequiresOneShot", err)
	}
	if _, err := sessionTurn(warmCtx, reloadedLegacy, fixtureToA, "", "warm", "q", 5*time.Second, time.Now(), nil); !errors.Is(err, errGroupRequiresOneShot) {
		t.Fatalf("direct warm sessionTurn on legacy meet-work group: err=%v, want errGroupRequiresOneShot", err)
	}
	assertZeroSessions(t, "refused legacy meet-work sessionTurn/warmTurn", mu, sessions)

	// 9. Stand-in launch regression on the stripped legacy group state.json:
	// exercises real chat.Invoke + stand-in binary with runner==nil.
	uncontainedHost(t)
	t.Setenv(chat.UnsafeLaunchEnv, "")
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("BASHY_NO_COACH", "1")
	t.Setenv("BASHY_ACP", "1")
	binDir := t.TempDir()
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	agyCap := t.TempDir()
	agyBin := writeStandIn(t, binDir, "agy", agyCap)
	t.Setenv(fleet.ToolBinaryOverrideEnv("agy"), agyBin)
	invokeTurnChat = chat.Invoke
	startTurnSession = chat.Start

	standInEv, err := runTurn(warmCtx, reloadedLegacy, "agy", "legacy stand-in regression", nil)
	if err != nil || standInEv.Status != statusOK {
		t.Fatalf("legacy meet-work stand-in turn: status=%s err=%v ev=%+v", standInEv.Status, err, standInEv)
	}
	standInArgv, _, standInCwd, standInCount := readCapturedStandIn(t, agyCap)
	if standInCount != 1 {
		t.Fatalf("legacy meet-work stand-in count = %d, want 1", standInCount)
	}
	if !slices.Contains(standInArgv, "-p") || slices.Contains(standInArgv, "-i") || slices.Contains(standInArgv, "acp") {
		t.Errorf("legacy meet-work stand-in argv = %q, want one-shot -p without -i/acp", standInArgv)
	}
	if !sameRepoDir(standInCwd, legacyGroup.Cwd) {
		t.Errorf("legacy meet-work stand-in cwd = %q, want %q", standInCwd, legacyGroup.Cwd)
	}
	settingsJSON := readSettingsArgJSON(t, standInArgv)
	var agySettings struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(settingsJSON), &agySettings); err != nil {
		t.Fatalf("legacy stand-in agy --settings invalid JSON: %v (%s)", err, settingsJSON)
	}
	if !slices.Contains(agySettings.Permissions.Deny, "write_file(*)") || !slices.Contains(agySettings.Permissions.Deny, "command(*)") || !slices.Contains(agySettings.Permissions.Deny, "mcp(*)") {
		t.Errorf("legacy stand-in agy --settings deny = %q, want write_file(*), command(*) and mcp(*)", agySettings.Permissions.Deny)
	}
}

// A-245: Reloading a group preserves its read-only one-shot turns.
func TestGroupReloadReadOnly(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	t.Setenv(ReadOnlyTurnsEnv, "")

	invokes, sessions, mu := captureTurnAuthority(t, nil)

	srv1 := serveTest(t)
	st := createChatRoomForTest(t, srv1, "Reload group", []string{fixtureToA, fixtureToB}, []string{fixtureCc})
	resp, raw := doJSON(t, srv1, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "Before reload"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("before reload post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)
	invIdx := assertAllInvokesGroupOneShot(t, "before reload", mu, invokes, 0, st.ID)
	assertZeroSessions(t, "before reload", mu, sessions)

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
	_ = assertAllInvokesGroupOneShot(t, "after reload", mu, invokes, invIdx, st.ID)
	assertZeroSessions(t, "after reload", mu, sessions)
}

// A-246: Command-line posts to a group keep the same read-only one-shot authority.
func TestGroupCommandReadOnly(t *testing.T) {
	chatRoomEnv(t)
	seatEverything(t)
	t.Setenv(ReadOnlyTurnsEnv, "")
	t.Setenv(meetDepthEnv, "")

	invokes, sessions, mu := captureTurnAuthority(t, nil)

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
	invIdx := assertAllInvokesGroupOneShot(t, "first CLI tell", mu, invokes, 0, st.ID)

	_ = runCmd(newTellCmd(), st.ID, "--json", "--", "Second CLI post")
	_ = assertAllInvokesGroupOneShot(t, "second CLI tell", mu, invokes, invIdx, st.ID)
	assertZeroSessions(t, "CLI group tells", mu, sessions)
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

	// 4. Unreadable record (both corrupt JSON and missing state.json) is read-only one-shot even with BASHY_MEET_READONLY unset.
	t.Setenv(ReadOnlyTurnsEnv, "")
	if err := os.WriteFile(filepath.Join(legacyDir, "state.json"), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runTurn(context.Background(), legacy, fixtureToA, "corrupt state", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("corrupt state turn: %v", err)
	}
	invIdx = assertAllInvokesGroupOneShot(t, "unreadable corrupt record", mu, invokes, invIdx, legacy.ID)

	if err := os.Remove(filepath.Join(legacyDir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := runTurn(context.Background(), legacy, fixtureToA, "missing state", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("missing state turn: %v", err)
	}
	invIdx = assertAllInvokesGroupOneShot(t, "unreadable missing record", mu, invokes, invIdx, legacy.ID)

	// 5. Unknown explicit kind value in state.json is read-only one-shot even with BASHY_MEET_READONLY unset.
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
	invIdx = assertAllInvokesGroupOneShot(t, "unknown explicit kind", mu, invokes, invIdx, unknownState.ID)

	// 6. Readable legacy record WITHOUT kind or chat_to/chat_cc whose stored cwd
	// lies under BASHY_HOME/meet-work is a legacy-resaved group and stays read-only
	// one-shot, while an older explicit room outside meet-work (above) kept authority.
	legacyGroupID := "2026-07-08-legacy-group-2222"
	legacyGroupDir, err := storeDir(legacyGroupID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacyGroupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyGroupWorkDir, err := prepareGroupWorkDir(legacyGroupID)
	if err != nil {
		t.Fatal(err)
	}
	legacyGroupBytes, err := json.Marshal(map[string]any{
		"schema":       "bashy-meet-v1",
		"id":           legacyGroupID,
		"topic":        "Legacy resaved group",
		"participants": []string{fixtureToA},
		"secretary":    "",
		"human":        fixtureHuman,
		"status":       "open",
		"cwd":          legacyGroupWorkDir,
		"created":      "2026-07-08T05:40:00Z",
		"round":        1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyGroupDir, "state.json"), legacyGroupBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	legacyGroupState, err := loadState(legacyGroupID)
	if err != nil {
		t.Fatalf("load legacy group state: %v", err)
	}
	if _, err := runTurn(context.Background(), legacyGroupState, fixtureToA, "legacy group cwd marker", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("legacy group cwd marker turn: %v", err)
	}
	_ = assertAllInvokesGroupOneShot(t, "legacy group meet-work cwd", mu, invokes, invIdx, legacyGroupState.ID)
	_ = sessIdx
}

// writeStandIn creates a small POSIX shell stand-in executable that records
// NUL-delimited argv, pwd, permission and connector settings to
// outDir, prints a short reply, and exits 0. Never invokes any real vendor program.
func writeStandIn(t *testing.T, dir, name, outDir string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := `#!/bin/sh
out="` + outDir + `"
mkdir -p "$out"
n=$(ls -1 "$out"/argv.* 2>/dev/null | wc -l | tr -d ' ')
argvf="$out/argv.$n"
envf="$out/env.$n"
cwdf="$out/cwd.$n"
: > "$argvf"
headless=0
for a in "$@"; do
  printf '%s\0' "$a" >> "$argvf"
  if [ "$a" = "-p" ] || [ "$a" = "run" ]; then
    headless=1
  fi
done
pwd > "$cwdf"
printf 'OPENCODE_PERMISSION=%s\n' "${OPENCODE_PERMISSION:-}" > "$envf"
printf 'ENABLE_CLAUDEAI_MCP_SERVERS=%s\n' "${ENABLE_CLAUDEAI_MCP_SERVERS:-}" >> "$envf"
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

func readCapturedStandIn(t *testing.T, outDir string) (argv []string, opencodePerm, cwd string, count int) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(outDir, "argv.*"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(matches)
	count = len(matches)
	if count == 0 {
		return nil, "", "", 0
	}
	rawArgs, err := os.ReadFile(matches[count-1])
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSuffix(string(rawArgs), "\x00")
	if text != "" {
		argv = strings.Split(text, "\x00")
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
	cwdPath := strings.Replace(matches[count-1], "argv.", "cwd.", 1)
	if rawCwd, err := os.ReadFile(cwdPath); err == nil {
		cwd = strings.TrimSpace(string(rawCwd))
	}
	return argv, opencodePerm, cwd, count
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
// Claude gets strict MCP configuration and disabled account connectors.
// agy receives one `--settings` argument denying `write_file(*)`, `mcp(*)` and
// `command(*)`. opencode receives `OPENCODE_PERMISSION={"edit":"deny","bash":"deny"}`.
// None receives an unattended flag. A tool without the required read-only
// protection cannot run the turn.
func TestGroupVendorArguments(t *testing.T) {
	chatRoomEnv(t)
	t.Setenv("ENABLE_CLAUDEAI_MCP_SERVERS", "true")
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
	// (runner == nil, exercising the full launch pipeline). Even with BASHY_ACP=1
	// and Steerable=true, every group turn must take the one-shot path in its
	// private mode-0700 empty workdir under BASHY_HOME (never group.Cwd).
	t.Setenv("BASHY_ACP", "1")
	callerProject := t.TempDir()
	group := &State{
		ID:           "2026-07-08-vendor-args-check-1234",
		Topic:        "Vendor read-only args check",
		Participants: []string{"claude", "agy", "opencode", "unprotected", "oneshot"},
		ChatTo:       []string{"claude", "agy", "opencode"},
		Human:        fixtureHuman,
		Initiator:    fixtureHuman,
		Status:       "open",
		Cwd:          callerProject,
		Steerable:    true,
		TurnTimeout:  "15s",
		Created:      fixedNow(),
	}
	if err := group.save(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dropWarm(group.ID, "") })
	wantWorkDir, err := groupWorkDir(group.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Before Claude's tool record declares read_only_args (if absent in the
	// embedded fleet snapshot), a group turn MUST refuse Claude rather than run
	// it without read-only protection.
	if len(claudeTool.CLI.Launch.Unsafe.ReadOnlyArgs) == 0 {
		if _, err := runTurn(context.Background(), group, "claude", "check without read_only_args", nil); err == nil {
			t.Fatal("claude without read_only_args must be refused on a group turn")
		}
		if _, _, _, n := readCapturedStandIn(t, claudeCap); n != 0 {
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

	// Exercise Claude group turn with roomQuestion{}=true and Steerable=true (runner==nil):
	// must take one-shot (-p) in private dir, never warm/steered/ACP.
	warmCtx := context.WithValue(context.Background(), roomQuestion{}, true)
	ev, err := runTurn(warmCtx, group, "claude", "check claude oneshot args", nil)
	if err != nil || ev.Status != statusOK {
		t.Fatalf("claude group turn: status=%s err=%v ev=%+v", ev.Status, err, ev)
	}
	argv, _, gotCwd, n := readCapturedStandIn(t, claudeCap)
	if n != 1 {
		t.Fatalf("claude stand-in invocations = %d, want 1", n)
	}
	if !slices.Contains(argv, "-p") {
		t.Errorf("claude group turn argv missing -p (must be one-shot, not steered): %q", argv)
	}
	if slices.Contains(argv, "acp") {
		t.Errorf("claude group turn argv unexpectedly used ACP: %q", argv)
	}
	if !slices.Contains(argv, "--strict-mcp-config") {
		t.Error("Claude group turn did not require an explicit MCP configuration")
	}
	for _, arg := range argv {
		if arg == "--mcp-config" || strings.HasPrefix(arg, "--mcp-config=") {
			t.Error("Claude group turn supplied an MCP configuration")
		}
	}
	env, err := os.ReadFile(filepath.Join(claudeCap, "env.0"))
	if err != nil || !slices.Contains(strings.Split(string(env), "\n"), "ENABLE_CLAUDEAI_MCP_SERVERS=false") {
		t.Errorf("Claude group turn did not override inherited connectors: %v", err)
	}
	if !hasArgPair(argv, "--permission-mode", "plan") {
		t.Errorf("claude argv missing --permission-mode plan: %q", argv)
	}
	if !slices.Contains(argv, "--disallowedTools=Bash,Edit,Write,NotebookEdit") {
		t.Errorf("claude argv missing --disallowedTools=Bash,Edit,Write,NotebookEdit: %q", argv)
	}
	if !sameRepoDir(gotCwd, wantWorkDir) || sameRepoDir(gotCwd, callerProject) {
		t.Errorf("claude group turn cwd = %q, want private dir %q (not %q)", gotCwd, wantWorkDir, callerProject)
	}
	assertNoUnattendedFlags(t, "claude oneshot", claudeWithRO.CLI.Launch.Unsafe, argv)

	// 3. Exercise agy group turn using the embedded agy tool's real read_only_args
	// under roomQuestion{} + Steerable=true + BASHY_ACP=1: must take one-shot -p (--print).
	ev, err = runTurn(warmCtx, group, "agy", "check agy args", nil)
	if err != nil || ev.Status != statusOK {
		t.Fatalf("agy group turn: status=%s err=%v ev=%+v", ev.Status, err, ev)
	}
	argv, _, gotCwd, n = readCapturedStandIn(t, agyCap)
	if n != 1 {
		t.Fatalf("agy stand-in invocations = %d, want 1", n)
	}
	if !slices.Contains(argv, "-p") {
		t.Errorf("agy group turn argv missing -p (--print one-shot): %q", argv)
	}
	if slices.Contains(argv, "-i") || slices.Contains(argv, "acp") {
		t.Errorf("agy group turn argv used interactive/ACP flags: %q", argv)
	}
	if !sameRepoDir(gotCwd, wantWorkDir) || sameRepoDir(gotCwd, callerProject) {
		t.Errorf("agy group turn cwd = %q, want private dir %q (not %q)", gotCwd, wantWorkDir, callerProject)
	}
	settingsCount := 0
	for _, arg := range argv {
		if arg == "--settings" || strings.HasPrefix(arg, "--settings=") {
			settingsCount++
		}
	}
	if settingsCount != 1 {
		t.Errorf("agy group turn received %d settings arguments, want one", settingsCount)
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
	if !slices.Contains(agySettings.Permissions.Deny, "write_file(*)") || !slices.Contains(agySettings.Permissions.Deny, "command(*)") || !slices.Contains(agySettings.Permissions.Deny, "mcp(*)") {
		t.Errorf("agy --settings permissions.deny = %q, want write_file(*), command(*) and mcp(*)", agySettings.Permissions.Deny)
	}
	assertNoUnattendedFlags(t, "agy", agyTool.CLI.Launch.Unsafe, argv)

	// 4. Exercise opencode group turn using the embedded opencode tool's real unsafe.env.
	ev, err = runTurn(warmCtx, group, "opencode", "check opencode env", nil)
	if err != nil || ev.Status != statusOK {
		t.Fatalf("opencode group turn: status=%s err=%v ev=%+v", ev.Status, err, ev)
	}
	argv, perm, gotCwd, n := readCapturedStandIn(t, opencodeCap)
	if n != 1 {
		t.Fatalf("opencode stand-in invocations = %d, want 1", n)
	}
	if !slices.Contains(argv, "run") || slices.Contains(argv, "acp") {
		t.Errorf("opencode group turn argv must be one-shot run, got %q", argv)
	}
	if !sameRepoDir(gotCwd, wantWorkDir) {
		t.Errorf("opencode group turn cwd = %q, want private dir %q", gotCwd, wantWorkDir)
	}
	const wantPerm = `{"edit":"deny","bash":"deny"}`
	if perm != wantPerm {
		t.Errorf("opencode OPENCODE_PERMISSION = %q, want %q", perm, wantPerm)
	}
	assertNoUnattendedFlags(t, "opencode", opencodeTool.CLI.Launch.Unsafe, argv)

	// Confirm zero warm seats were created for this group room.
	warmSeats.Range(func(k, _ any) bool {
		if key := k.(seatKey); key.room == group.ID {
			t.Errorf("unexpected warm seat registered for group room: %+v", key)
		}
		return true
	})

	// 5. Even with BASHY_ALLOW_UNSAFE_AGENT_LAUNCH=1 set on the host, a group
	// turn still enforces read-only flags and strips unattended flags.
	t.Setenv(chat.UnsafeLaunchEnv, "1")
	ev, err = runTurn(context.Background(), group, "claude", "check claude under unsafe env", nil)
	if err != nil || ev.Status != statusOK {
		t.Fatalf("claude group turn under unsafe env: status=%s err=%v ev=%+v", ev.Status, err, ev)
	}
	argv, _, _, _ = readCapturedStandIn(t, claudeCap)
	if !slices.Contains(argv, "-p") || !hasArgPair(argv, "--permission-mode", "plan") || !slices.Contains(argv, "--disallowedTools=Bash,Edit,Write,NotebookEdit") {
		t.Errorf("claude argv under unsafe env missing one-shot read-only args: %q", argv)
	}
	assertNoUnattendedFlags(t, "claude under unsafe env", claudeWithRO.CLI.Launch.Unsafe, argv)
	t.Setenv(chat.UnsafeLaunchEnv, "")

	// 6. A tool without required read-only protection cannot run the turn.
	if _, err := runTurn(context.Background(), group, "unprotected", "must refuse", nil); err == nil {
		t.Fatal("unprotected tool must be refused on a group turn")
	}
	if _, _, _, n := readCapturedStandIn(t, unprotectedCap); n != 0 {
		t.Fatalf("unprotected stand-in ran %d times, want 0", n)
	}

	// 7. A one-shot-unsafe tool (unsafe.one_shot=true) cannot run the turn.
	if _, err := runTurn(context.Background(), group, "oneshot", "must refuse oneshot", nil); err == nil {
		t.Fatal("one_shot tool must be refused on a group turn")
	}
	if _, _, _, n := readCapturedStandIn(t, oneshotCap); n != 0 {
		t.Fatalf("oneshot stand-in ran %d times, want 0", n)
	}
}
