//go:build !windows

package meet

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
)

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func setupGroupTrustStandIns(t *testing.T) (shortHome, binDir string, claudeRO fleet.Tool) {
	t.Helper()
	chatRoomEnv(t)
	uncontainedHost(t)
	t.Setenv(ReadOnlyTurnsEnv, "")
	t.Setenv(chat.UnsafeLaunchEnv, "")
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("BASHY_NO_COACH", "1")
	t.Setenv("BASHY_ACP", "0")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("GEMINI_CLI_HOME", "")

	// Short temp root so macOS unix socket paths stay well under 104 bytes.
	var err error
	shortHome, err = os.MkdirTemp(testTempRoot(), "gt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortHome) })
	t.Setenv("HOME", shortHome)
	t.Setenv("USERPROFILE", shortHome)
	t.Setenv("BASHY_HOME", shortHome)
	t.Setenv("BASHY_ASK_DIR", filepath.Join(shortHome, "ask"))
	runtimeDir := filepath.Join(shortHome, "rt")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

	// Re-seed the synthetic team bench under shortHome so POST /api/rooms works.
	poolDir := filepath.Join(shortHome, "fleet", "pool")
	if err := os.MkdirAll(poolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"bindings":["` + fixtureToA + `","` + fixtureToB + `","` + fixtureCc + `"]}`
	if err := os.WriteFile(filepath.Join(poolDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}

	binDir = t.TempDir()
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cat := fleet.New()
	claudeTool, ok := cat.Tool("claude")
	if !ok {
		t.Fatal("baseline claude tool missing")
	}
	claudeRO = claudeTool
	claudeRO.CLI.Launch.Unsafe.ReadOnlyArgs = []string{
		"--permission-mode",
		"plan",
		"--disallowedTools=Bash,Edit,Write,NotebookEdit",
	}
	if err := cat.SaveTool(claudeRO); err != nil {
		t.Fatal(err)
	}
	return shortHome, binDir, claudeRO
}

func writeGroupTrustStandIn(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\nprintf 'stand-in reply from %s\\n' " + shellQuote(name) + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// A-255: A group turn never sets up vendor trust. Stand-ins verify that
// starting and finishing a group turn leaves existing trust and permission
// files unchanged and absent files absent. Direct chats and explicit rooms
// retain their startup rules.
func TestGroupTrustFilesUnchanged(t *testing.T) {
	shortHome, binDir, _ := setupGroupTrustStandIns(t)
	for _, tool := range []string{"claude", "agy", "opencode", "codex"} {
		t.Setenv(fleet.ToolBinaryOverrideEnv(tool), writeGroupTrustStandIn(t, binDir, tool))
	}

	work := t.TempDir()
	claudeFile := filepath.Join(shortHome, ".claude.json")
	agyFile := filepath.Join(shortHome, ".gemini", "antigravity-cli", "settings.json")
	codexFile := filepath.Join(shortHome, ".codex", "config.toml")
	opencodeFile := filepath.Join(work, "opencode.json")

	group := &State{
		ID:           "2026-07-08-group-trust-check-2551",
		Topic:        "Group trust files unchanged",
		Participants: []string{"claude", "agy", "opencode", "codex"},
		ChatTo:       []string{"claude", "agy", "opencode", "codex"},
		Human:        fixtureHuman,
		Initiator:    fixtureHuman,
		Status:       "open",
		Cwd:          work,
		TurnTimeout:  "15s",
		Created:      fixedNow(),
	}
	if err := group.save(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dropWarm(group.ID, "") })

	runGroupTurns := func(label string) {
		t.Helper()
		for _, agent := range []string{"claude", "agy", "opencode", "codex"} {
			ev, err := runTurn(context.Background(), group, agent, label, nil)
			if err != nil || ev.Status != statusOK {
				t.Fatalf("%s %s: status=%s err=%v ev=%+v", label, agent, ev.Status, err, ev)
			}
		}
	}

	// Absent trust/permission files stay absent.
	runGroupTurns("absent")
	for _, p := range []string{claudeFile, agyFile, codexFile, opencodeFile} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("absent file %s was created by a group turn: err=%v", p, err)
		}
	}

	// Existing trust/permission files stay byte-for-byte unchanged.
	sentinelFiles := map[string][]byte{
		claudeFile:   []byte("{\"projects\":{\"/other/trusted\":{\"hasTrustDialogAccepted\":true}}}\n"),
		agyFile:      []byte("{\"trustedWorkspaces\":[\"/other/trusted\"]}\n"),
		codexFile:    []byte("[projects.\"/other/trusted\"]\ntrust_level = \"trusted\"\n"),
		opencodeFile: []byte("{\"provider\":{\"sentinel\":\"keep-byte-exact\"}}\n"),
	}
	for path, content := range sentinelFiles {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runGroupTurns("existing")
	for path, want := range sentinelFiles {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s after group turns: %v", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("file %s modified by group turn:\ngot:  %q\nwant: %q", path, got, want)
		}
	}

	// Explicit rooms retain their startup rules (preseed still runs).
	explicitWork := t.TempDir()
	explicit := &State{
		ID:           "2026-07-08-explicit-trust-2552",
		Kind:         roomKindMeeting,
		Topic:        "Explicit room keeps startup trust",
		Participants: []string{"claude"},
		Human:        fixtureHuman,
		Initiator:    fixtureHuman,
		Status:       "open",
		Cwd:          explicitWork,
		TurnTimeout:  "15s",
		Created:      fixedNow(),
	}
	if err := explicit.save(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dropWarm(explicit.ID, "") })
	if _, _, strict := turnAuthorityFor(explicit); strict {
		t.Fatalf("explicit room unexpectedly marked groupStrict=true")
	}
	t.Setenv(ReadOnlyTurnsEnv, "1")
	if ev, err := runTurn(context.Background(), explicit, "claude", "explicit headless", nil); err != nil || ev.Status != statusOK {
		t.Fatalf("explicit room claude turn: status=%s err=%v", ev.Status, err)
	}
	if raw, err := os.ReadFile(claudeFile); err != nil || !strings.Contains(string(raw), filepath.Base(explicitWork)) {
		t.Errorf("explicit room turn did not preseed .claude.json for %s: err=%v body=%s", explicitWork, err, string(raw))
	}

	// Direct chats (1:1 DM) retain their startup rules (NoTrust=false).
	dmWork := t.TempDir()
	if res, err := chat.Invoke(context.Background(), chat.Options{
		Agent:       "claude",
		Instruction: "direct chat turn",
		Full:        true,
		Cwd:         dmWork,
		PTY:         true,
		ReadOnly:    true,
	}, nil); err != nil {
		t.Fatalf("direct chat claude turn: %v (out=%q)", err, res.Output)
	}
	if raw, err := os.ReadFile(claudeFile); err != nil || !strings.Contains(string(raw), filepath.Base(dmWork)) {
		t.Errorf("direct chat turn did not preseed .claude.json for %s: err=%v body=%s", dmWork, err, string(raw))
	}
}

// A-256: A group child has no terminal and reads EOF from null standard input.
// No trust or permission prompt is answered automatically. Ordinary prose about
// permission is still a valid answer. A failed empty turn shows one note and
// other participants can still answer.
func TestGroupNoTerminalOrInput(t *testing.T) {
	shortHome, binDir, _ := setupGroupTrustStandIns(t)
	seatEverything(t)

	traceFile := filepath.Join(t.TempDir(), "child.trace")
	failFlag := filepath.Join(t.TempDir(), "fail.flag")
	claudePath := filepath.Join(binDir, "claude")
	claudeScript := `#!/bin/sh
t0=0; [ -t 0 ] && t0=1
t1=0; [ -t 1 ] && t1=1
t2=0; [ -t 2 ] && t2=1
n=$(dd bs=64 count=1 2>/dev/null | wc -c | tr -d ' ')
printf 'TTY:%s:%s:%s\nSTDIN_BYTES:%s\n' "$t0" "$t1" "$t2" "$n" >> ` + shellQuote(traceFile) + `
if [ -f ` + shellQuote(failFlag) + ` ]; then
  printf 'private stderr refusal\n' >&2
  exit 1
fi
printf 'Quick safety check: Do you trust this folder? Allow once or always allow is a permission prompt — answering in ordinary prose.\n'
`
	if err := os.WriteFile(claudePath, []byte(claudeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	codexPath := writeGroupTrustStandIn(t, binDir, "codex")

	t.Setenv(fleet.ToolBinaryOverrideEnv("claude"), claudePath)
	t.Setenv(fleet.ToolBinaryOverrideEnv("codex"), codexPath)

	oldRunner := apiRunner
	apiRunner = func() chat.Runner { return nil }
	t.Cleanup(func() { apiRunner = oldRunner })

	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "No terminal or input", []string{fixtureToB, fixtureToA}, []string{fixtureCc})
	t.Cleanup(func() { dropWarm(st.ID, "") })
	st.TurnTimeout = "15s"
	if err := st.save(); err != nil {
		t.Fatal(err)
	}

	// 1. Child has no terminal, reads immediate EOF from null stdin (0 bytes),
	// writes no trust file, and ordinary prose about permission stays valid.
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{
		"text": "Explain how permission prompts work.",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post 1: status %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	traceBytes, err := os.ReadFile(traceFile)
	if err != nil {
		t.Fatalf("read child trace: %v", err)
	}
	trace := string(traceBytes)
	if !strings.Contains(trace, "TTY:0:0:0\n") {
		t.Errorf("group child attached to a terminal: trace=%q", trace)
	}
	if !strings.Contains(trace, "STDIN_BYTES:0\n") {
		t.Errorf("group child received interactive input instead of null EOF: trace=%q", trace)
	}
	if _, statErr := os.Stat(filepath.Join(shortHome, ".claude.json")); !os.IsNotExist(statErr) {
		t.Errorf(".claude.json was created during group turn: %v", statErr)
	}

	proseTurns := turnsBy(t, st.ID, fixtureToB)
	if len(proseTurns) != 1 || proseTurns[0].Status != statusOK || !strings.Contains(proseTurns[0].Text, "answering in ordinary prose.") {
		t.Fatalf("ordinary permission prose turn = %+v, want 1 statusOK reply", proseTurns)
	}
	otherTurns := turnsBy(t, st.ID, fixtureToA)
	if len(otherTurns) != 1 || otherTurns[0].Status != statusOK || !strings.Contains(otherTurns[0].Text, "stand-in reply from codex") {
		t.Fatalf("other participant turns = %+v, want 1 statusOK reply", otherTurns)
	}
	for _, ev := range mustTranscript(t, st.ID) {
		if ev.Kind == "note" {
			t.Errorf("unexpected room note after valid permission prose: %+v", ev)
		}
	}

	// 2. A failed empty turn records one generic stop note (A-243) without
	// leaking stderr details while other participants still answer.
	if err := os.WriteFile(failFlag, []byte("fail\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resp, raw = doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{
		"text": "Second question while one participant fails.",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post 2: status %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	if turns := turnsBy(t, st.ID, fixtureToA); len(turns) != 2 || turns[1].Status != statusOK {
		t.Fatalf("%s second turn = %+v, want statusOK", fixtureToA, turns)
	}
	if turns := turnsBy(t, st.ID, fixtureToB); len(turns) != 2 || turns[1].Status != statusError || turns[1].Text != "" {
		t.Fatalf("%s second turn = %+v, want empty statusError turn", fixtureToB, turns)
	}
	var notes []Event
	for _, ev := range mustTranscript(t, st.ID) {
		if strings.Contains(ev.Text, "private stderr refusal") {
			t.Errorf("stderr detail leaked into transcript: %+v", ev)
		}
		if ev.Kind == "note" {
			notes = append(notes, ev)
		}
	}
	wantNote := fixtureToB + " did not answer this message: its turn stopped."
	if len(notes) != 1 || notes[0].Text != wantNote {
		t.Fatalf("room notes = %+v, want single note %q", notes, wantNote)
	}
}
