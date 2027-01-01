//go:build !windows

package meet

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
)

func writeOneShotStandIn(t *testing.T, dir, name, outDir, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := `#!/bin/sh
out=` + shellQuote(outDir) + `
mkdir -p "$out"
n=$(ls -1 "$out"/argv.* 2>/dev/null | wc -l | tr -d ' ')
: > "$out/argv.$n"
for a in "$@"; do
  printf '%s\0' "$a" >> "$out/argv.$n"
done
pwd > "$out/cwd.$n"
` + body + `
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func readOneShotCapture(t *testing.T, outDir string) (argv []string, cwd string, count int) {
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
	text := strings.TrimSuffix(string(rawArgs), "\x00")
	if text != "" {
		argv = strings.Split(text, "\x00")
	}
	cwdPath := strings.Replace(matches[count-1], "argv.", "cwd.", 1)
	if rawCwd, err := os.ReadFile(cwdPath); err == nil {
		cwd = strings.TrimSpace(string(rawCwd))
	}
	return argv, cwd, count
}

// A-258: Every read-only group turn runs once without interaction in an empty
// private working directory made for that conversation under BASHY_HOME with
// mode 0700. It never uses the caller's project or a warm session, steering or
// ACP. The prompt carries only the conversation's own context. The same
// read-only launch and permission rules apply. A refused tool request does not
// discard an otherwise valid answer.
func TestGroupOneShotPrivateDirectory(t *testing.T) {
	shortHome, binDir, claudeRO := setupGroupTrustStandIns(t)
	seatEverything(t)
	t.Setenv("BASHY_ACP", "1") // ACP enabled globally must never route group turns over ACP

	// Create a non-empty caller project folder and chdir into it so any
	// accidental inheritance of os.Getwd() or project files is immediately caught.
	projectDir := t.TempDir()
	projectSentinel := filepath.Join(projectDir, "project-secret.txt")
	if err := os.WriteFile(projectSentinel, []byte("PRIVATE_PROJECT_FILE_9876\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origWd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(projectDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWd) })

	// Add an agy team member beside Claude so both Claude (-p) and agy (-p / --print)
	// are verified end-to-end through the real room post pipeline.
	const fixtureAgy = "agy-gemini3.5-flash"
	poolSettings := `{"bindings":["` + fixtureToB + `","` + fixtureAgy + `","` + fixtureCc + `"]}`
	if err := os.WriteFile(filepath.Join(shortHome, "fleet", "pool", "settings.json"), []byte(poolSettings), 0o600); err != nil {
		t.Fatal(err)
	}

	cat := fleet.New()
	agyTool, ok := cat.Tool("agy")
	if !ok {
		t.Fatal("baseline agy tool missing")
	}

	captureRoot := t.TempDir()
	claudeCap := filepath.Join(captureRoot, "claude")
	agyCap := filepath.Join(captureRoot, "agy")

	// Claude stand-in simulates a blocked Write tool call in stream-json followed
	// by a valid text answer and permission_denials in result.
	claudeBody := `printf '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tu1","name":"Write","input":{"file_path":"blocked.txt"}}]},"session_id":"s-oneshot"}\n'
printf '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tu1","is_error":true,"content":"Error: Write requires permission and is disallowed; do you want to allow this tool?"}]},"session_id":"s-oneshot"}\n'
printf '{"type":"assistant","message":{"content":[{"type":"text","text":"Claude read-only answer: cannot create files here."}]},"session_id":"s-oneshot"}\n'
printf '{"type":"result","subtype":"success","is_error":false,"permission_denials":[{"tool_name":"Write"}],"session_id":"s-oneshot"}\n'`

	// agy stand-in simulates a blocked write_file tool call on stderr + stream-json
	// followed by a valid agent_response answer.
	agyBody := `printf 'Tool write_file blocked by permission policy: write_file(*) requires permission (do you want to allow? denied)\n' >&2
printf '{"event":"step_update","step_update":{"step_index":1,"step_type":"tool_call","state":"denied","error":"write_file(*) denied"}}\n'
printf '{"event":"step_update","step_update":{"step_index":2,"step_type":"agent_response","text_delta":"AGY read-only answer: file creation refused."}}\n'
printf '{"event":"result","result":{"status":"SUCCESS","response":"AGY read-only answer: file creation refused."}}\n'`

	claudeBin := writeOneShotStandIn(t, binDir, "claude", claudeCap, claudeBody)
	agyBin := writeOneShotStandIn(t, binDir, "agy", agyCap, agyBody)
	t.Setenv(fleet.ToolBinaryOverrideEnv("claude"), claudeBin)
	t.Setenv(fleet.ToolBinaryOverrideEnv("agy"), agyBin)

	oldRunner := apiRunner
	apiRunner = func() chat.Runner { return nil }
	t.Cleanup(func() { apiRunner = oldRunner })

	srv := serveTest(t)

	// 1. Two conversations each get their own distinct, private mode-0700 empty
	// working directory under BASHY_HOME (never projectDir).
	room1 := createChatRoomForTest(t, srv, "One-shot room 1", []string{fixtureToB, fixtureAgy}, []string{fixtureCc})
	room2 := createChatRoomForTest(t, srv, "One-shot room 2", []string{fixtureToB, fixtureAgy}, []string{fixtureCc})
	t.Cleanup(func() {
		dropWarm(room1.ID, "")
		dropWarm(room2.ID, "")
	})
	dir1, err := groupWorkDir(room1.ID)
	if err != nil {
		t.Fatal(err)
	}
	dir2, err := groupWorkDir(room2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if dir1 == dir2 {
		t.Fatalf("two conversations shared private work directory %q", dir1)
	}
	if !strings.HasPrefix(dir1, filepath.Clean(shortHome)+string(os.PathSeparator)) {
		t.Errorf("room1 private work dir %q is not under BASHY_HOME %q", dir1, shortHome)
	}
	if sameRepoDir(room1.Cwd, projectDir) || !sameRepoDir(room1.Cwd, dir1) {
		t.Errorf("room1.Cwd = %q, want private dir %q (not caller project %q)", room1.Cwd, dir1, projectDir)
	}
	for label, d := range map[string]string{"room1": dir1, "room2": dir2} {
		info, err := os.Lstat(d)
		if err != nil {
			t.Fatalf("%s private dir %q missing: %v", label, d, err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("%s private dir %q is not a real directory", label, d)
		}
		if info.Mode().Perm() != 0o700 {
			t.Errorf("%s private dir %q mode = %04o, want 0700", label, d, info.Mode().Perm())
		}
		if entries, err := os.ReadDir(d); err != nil || len(entries) != 0 {
			t.Errorf("%s private dir %q not empty: entries=%d err=%v", label, d, len(entries), err)
		}
	}

	// Poison room1's stored Context with a project file and Steerable=true to
	// prove group turns carry only the conversation's own transcript and never
	// attach project files or use steering/warm sessions.
	room1.Context = []string{projectSentinel}
	room1.Steerable = true
	room1.TurnTimeout = "15s"
	if err := room1.save(); err != nil {
		t.Fatal(err)
	}

	// 2. Post a message to room1: both Claude and agy run one-shot in dir1,
	// blocked tool invocations do NOT discard their valid answers, and prompt
	// contains the conversation transcript without project files.
	const msgText = "UNIQUE_ROOM1_PROMPT_4455 please try creating a file and answer."
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+room1.ID+"/post", map[string]string{"text": msgText})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post room1: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &room1)

	// Verify Claude launch: -p, read-only args, no unattended/acceptEdits/acp,
	// ran in dir1, prompt had room transcript and NOT projectSentinel content.
	cArgv, cCwd, cCount := readOneShotCapture(t, claudeCap)
	if cCount != 1 {
		t.Fatalf("claude invocations = %d, want 1", cCount)
	}
	if !slices.Contains(cArgv, "-p") || slices.Contains(cArgv, "acp") {
		t.Errorf("claude argv = %q, want one-shot -p without acp", cArgv)
	}
	if !hasArgPair(cArgv, "--permission-mode", "plan") || !slices.Contains(cArgv, "--disallowedTools=Bash,Edit,Write,NotebookEdit") {
		t.Errorf("claude argv missing read-only args: %q", cArgv)
	}
	assertNoUnattendedFlags(t, "A-258 claude", claudeRO.CLI.Launch.Unsafe, cArgv)
	if !sameRepoDir(cCwd, dir1) || sameRepoDir(cCwd, projectDir) {
		t.Errorf("claude cwd = %q, want %q (not %q)", cCwd, dir1, projectDir)
	}
	if len(cArgv) == 0 {
		t.Fatal("claude argv unexpectedly empty")
	}
	cPrompt := cArgv[len(cArgv)-1]
	if !strings.Contains(cPrompt, msgText) {
		t.Errorf("claude prompt missing conversation transcript text %q", msgText)
	}
	if strings.Contains(cPrompt, "PRIVATE_PROJECT_FILE_9876") {
		t.Errorf("claude prompt leaked project file content")
	}

	// Verify agy launch: -p (--print), --settings deny write_file(*)/command(*),
	// no -i/acp/unattended, ran in dir1, prompt had room transcript only.
	aArgv, aCwd, aCount := readOneShotCapture(t, agyCap)
	if aCount != 1 {
		t.Fatalf("agy invocations = %d, want 1", aCount)
	}
	if !slices.Contains(aArgv, "-p") || slices.Contains(aArgv, "-i") || slices.Contains(aArgv, "acp") {
		t.Errorf("agy argv = %q, want one-shot -p (--print) without -i/acp", aArgv)
	}
	assertNoUnattendedFlags(t, "A-258 agy", agyTool.CLI.Launch.Unsafe, aArgv)
	agySettingsJSON := readSettingsArgJSON(t, aArgv)
	var agySettings struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(agySettingsJSON), &agySettings); err != nil {
		t.Fatalf("agy --settings JSON invalid: %v (%s)", err, agySettingsJSON)
	}
	if !slices.Contains(agySettings.Permissions.Deny, "write_file(*)") || !slices.Contains(agySettings.Permissions.Deny, "command(*)") {
		t.Errorf("agy deny list = %q, want write_file(*) and command(*)", agySettings.Permissions.Deny)
	}
	if !sameRepoDir(aCwd, dir1) || sameRepoDir(aCwd, projectDir) {
		t.Errorf("agy cwd = %q, want %q (not %q)", aCwd, dir1, projectDir)
	}
	if len(aArgv) == 0 {
		t.Fatal("agy argv unexpectedly empty")
	}
	aPrompt := aArgv[len(aArgv)-1]
	if !strings.Contains(aPrompt, msgText) {
		t.Errorf("agy prompt missing conversation transcript text %q", msgText)
	}
	if strings.Contains(aPrompt, "PRIVATE_PROJECT_FILE_9876") {
		t.Errorf("agy prompt leaked project file content")
	}

	// Verify both valid answers survived the blocked tool invocations, with NO
	// permission-stop note and NO trust files written.
	claudeTurns := turnsBy(t, room1.ID, fixtureToB)
	if len(claudeTurns) != 1 || claudeTurns[0].Status != statusOK || !strings.Contains(claudeTurns[0].Text, "Claude read-only answer: cannot create files here.") {
		t.Fatalf("claude turns = %+v, want 1 statusOK turn preserving valid answer", claudeTurns)
	}
	agyTurns := turnsBy(t, room1.ID, fixtureAgy)
	if len(agyTurns) != 1 || agyTurns[0].Status != statusOK || !strings.Contains(agyTurns[0].Text, "AGY read-only answer: file creation refused.") {
		t.Fatalf("agy turns = %+v, want 1 statusOK turn preserving valid answer", agyTurns)
	}
	for _, ev := range mustTranscript(t, room1.ID) {
		if ev.Kind == "note" && strings.Contains(ev.Text, "needs your permission first") {
			t.Errorf("blocked tool invocation falsely recorded permission note: %+v", ev)
		}
	}
	for _, p := range []string{
		filepath.Join(shortHome, ".claude.json"),
		filepath.Join(shortHome, ".gemini", "antigravity-cli", "settings.json"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("group one-shot turn wrote trust/settings file %s: err=%v", p, err)
		}
	}
	warmSeats.Range(func(k, _ any) bool {
		if key := k.(seatKey); key.room == room1.ID {
			t.Errorf("unexpected warm seat registered for group room1: %+v", key)
		}
		return true
	})

	// 3. Follow-up turn in room1 carries the prior transcript in its prompt.
	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+room1.ID+"/post", map[string]string{"text": "Second question in room1"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("second post room1: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &room1)
	cArgv2, _, cCount2 := readOneShotCapture(t, claudeCap)
	if cCount2 != 2 {
		t.Fatalf("claude follow-up invocations = %d, want 2", cCount2)
	}
	if len(cArgv2) == 0 {
		t.Fatal("claude follow-up argv unexpectedly empty")
	}
	followPrompt := cArgv2[len(cArgv2)-1]
	if !strings.Contains(followPrompt, "Claude read-only answer: cannot create files here.") || !strings.Contains(followPrompt, "Second question in room1") {
		t.Errorf("follow-up prompt missing conversation transcript history: %q", followPrompt)
	}

	// 4. Refuse non-empty private work directory at launch and NEVER delete user data.
	userFile := filepath.Join(dir2, "precious-user-data.txt")
	const userData = "DO_NOT_DELETE_USER_DATA_1122\n"
	if err := os.WriteFile(userFile, []byte(userData), 0o600); err != nil {
		t.Fatal(err)
	}
	ev, runErr := runTurn(context.Background(), &room2, fixtureToB, "must refuse non-empty dir", nil)
	if runErr == nil || ev.Status != statusError {
		t.Fatalf("non-empty private dir turn: status=%s err=%v, want refusal", ev.Status, runErr)
	}
	if _, _, cCountAfter := readOneShotCapture(t, claudeCap); cCountAfter != cCount2 {
		t.Fatalf("claude launched despite non-empty private dir: count %d -> %d", cCount2, cCountAfter)
	}
	gotUserData, readErr := os.ReadFile(userFile)
	if readErr != nil || string(gotUserData) != userData {
		t.Fatalf("user file in non-empty private dir was altered or deleted: got=%q err=%v", string(gotUserData), readErr)
	}

	// Also refuse a hidden dotfile without deleting it.
	if err := os.Remove(userFile); err != nil {
		t.Fatal(err)
	}
	dotFile := filepath.Join(dir2, ".hidden-keep")
	if err := os.WriteFile(dotFile, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, dotErr := prepareGroupWorkDir(room2.ID); dotErr == nil {
		t.Fatalf("prepareGroupWorkDir must refuse directory containing hidden dotfile")
	}
	if b, err := os.ReadFile(dotFile); err != nil || string(b) != "keep\n" {
		t.Fatalf("hidden dotfile was altered or deleted: got=%q err=%v", string(b), err)
	}
	if err := os.Remove(dotFile); err != nil {
		t.Fatal(err)
	}

	// Also refuse non-0700 mode without deleting or silently widening.
	if err := os.Chmod(dir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, modeErr := prepareGroupWorkDir(room2.ID); modeErr == nil {
		t.Fatalf("prepareGroupWorkDir must refuse directory with mode 0755")
	}
	if err := os.Chmod(dir2, 0o700); err != nil {
		t.Fatal(err)
	}

	// 5. Ordinary explicit rooms preserve their own project Cwd and steerable/warm paths.
	explicit := &State{
		ID:           "2026-07-08-explicit-preserves-cwd-2580",
		Kind:         roomKindMeeting,
		Topic:        "Explicit room keeps project dir",
		Participants: []string{fixtureToB},
		Human:        fixtureHuman,
		Initiator:    fixtureHuman,
		Status:       "open",
		Cwd:          projectDir,
		TurnTimeout:  "15s",
		Created:      fixedNow(),
	}
	if err := explicit.save(); err != nil {
		t.Fatal(err)
	}
	invokes, sessions, mu := captureTurnAuthority(t, nil)
	if _, err := runTurn(context.Background(), explicit, fixtureToB, "explicit keeps cwd", fakeRunner{reply: "ok"}); err != nil {
		t.Fatalf("explicit room turn: %v", err)
	}
	mu.Lock()
	if len(*invokes) != 1 || !sameRepoDir((*invokes)[0].Cwd, projectDir) || (*invokes)[0].NoTrust {
		t.Errorf("explicit room invoke = %+v, want Cwd=%q NoTrust=false", *invokes, projectDir)
	}
	mu.Unlock()
	_, _ = sessionTurn(context.Background(), explicit, fixtureToB, "", "explicit steered", "q", 5*time.Second, fixedNow(), nil)
	mu.Lock()
	if len(*sessions) != 1 {
		t.Errorf("explicit room steered sessions = %d, want 1", len(*sessions))
	}
	mu.Unlock()
}
