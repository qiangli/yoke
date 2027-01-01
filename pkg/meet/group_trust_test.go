//go:build !windows

package meet

import (
	"bytes"
	"context"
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

func listDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names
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
	script := `#!/bin/sh
has_prompt=0
for a in "$@"; do
  case "$a" in
    -p|-i|run|exec|*"You are a participant"*|*"direct chat turn"*)
      has_prompt=1
      ;;
  esac
done
if [ "$has_prompt" -eq 0 ]; then
  stty -echo -icanon 2>/dev/null || true
  printf 'ready\n'
  IFS= read -r _line || true
fi
printf 'stand-in reply from %s\n' ` + shellQuote(name) + `
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// A-255: A group turn never sets up vendor trust. Existing trust or permission
// files in the home and working folder stay unchanged through startup, answer
// and stop with stand-ins. Absent files stay absent. Direct chats and explicit
// rooms retain their startup rules.
func TestGroupTrustFilesUnchanged(t *testing.T) {
	shortHome, binDir, _ := setupGroupTrustStandIns(t)

	claudeBin := writeGroupTrustStandIn(t, binDir, "claude")
	agyBin := writeGroupTrustStandIn(t, binDir, "agy")
	opencodeBin := writeGroupTrustStandIn(t, binDir, "opencode")
	codexBin := writeGroupTrustStandIn(t, binDir, "codex")

	t.Setenv(fleet.ToolBinaryOverrideEnv("claude"), claudeBin)
	t.Setenv(fleet.ToolBinaryOverrideEnv("agy"), agyBin)
	t.Setenv(fleet.ToolBinaryOverrideEnv("opencode"), opencodeBin)
	t.Setenv(fleet.ToolBinaryOverrideEnv("codex"), codexBin)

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

	runAllGroupTurns := func(t *testing.T, label string) {
		t.Helper()
		// 1. Headless one-shot PTY (claude) and pipe (agy, opencode, codex).
		for _, agent := range []string{"claude", "agy", "opencode", "codex"} {
			ev, err := runTurn(context.Background(), group, agent, label+" headless", nil)
			if err != nil || ev.Status != statusOK {
				t.Fatalf("%s headless %s: status=%s err=%v ev=%+v", label, agent, ev.Status, err, ev)
			}
		}
		// 2. Warm/steerable PTY sessions (start, answer, stop).
		warmCtx := context.WithValue(context.Background(), roomQuestion{}, true)
		for _, agent := range []string{"claude", "agy", "opencode", "codex"} {
			ev, err := runTurn(warmCtx, group, agent, label+" warm", nil)
			if err != nil || ev.Status != statusOK {
				t.Fatalf("%s warm %s: status=%s err=%v ev=%+v", label, agent, ev.Status, err, ev)
			}
		}
		// 3. Stored kind overrides an in-memory State copy that claims explicit meeting.
		mutated := *group
		mutated.ChatTo = nil
		mutated.ChatCc = nil
		mutated.Kind = roomKindMeeting
		if ev, err := runTurn(context.Background(), &mutated, "claude", label+" mutated", nil); err != nil || ev.Status != statusOK {
			t.Fatalf("%s mutated state claude: status=%s err=%v", label, ev.Status, err)
		}
		dropWarm(group.ID, "")
	}

	// Phase 1: absent trust/permission files stay absent through start, answer, stop.
	workBefore := listDirNames(t, work)
	runAllGroupTurns(t, "absent")
	for _, p := range []string{claudeFile, agyFile, codexFile, opencodeFile} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("absent file %s was created by a group turn: err=%v", p, err)
		}
	}
	if got := listDirNames(t, work); !slices.Equal(got, workBefore) {
		t.Errorf("work folder changed after absent-phase group turns: got %v, want %v", got, workBefore)
	}

	// Phase 2: pre-existing trust/permission files stay byte-for-byte unchanged.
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
	workBeforeExisting := listDirNames(t, work)
	runAllGroupTurns(t, "existing")
	for path, want := range sentinelFiles {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s after group turns: %v", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("file %s modified by group turn:\ngot:  %q\nwant: %q", path, got, want)
		}
	}
	if got := listDirNames(t, work); !slices.Equal(got, workBeforeExisting) {
		t.Errorf("work folder changed after existing-phase group turns: got %v, want %v", got, workBeforeExisting)
	}

	// Phase 3: explicit rooms retain their startup rules (preseed still runs).
	explicitWork := t.TempDir()
	explicit := &State{
		ID:           "2026-07-08-explicit-trust-2552",
		Kind:         roomKindMeeting,
		Topic:        "Explicit room keeps startup trust",
		Participants: []string{"claude", "opencode"},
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
	// Run under BASHY_MEET_READONLY=1 to verify even read-only explicit rooms keep
	// their startup rules (groupStrict=false, NoTrust=false).
	t.Setenv(ReadOnlyTurnsEnv, "1")
	if ev, err := runTurn(context.Background(), explicit, "claude", "explicit headless", nil); err != nil || ev.Status != statusOK {
		t.Fatalf("explicit room claude turn: status=%s err=%v", ev.Status, err)
	}
	warmCtx := context.WithValue(context.Background(), roomQuestion{}, true)
	if ev, err := runTurn(warmCtx, explicit, "opencode", "explicit warm", nil); err != nil || ev.Status != statusOK {
		t.Fatalf("explicit room opencode warm turn: status=%s err=%v", ev.Status, err)
	}
	dropWarm(explicit.ID, "")

	claudeAfterExplicit, err := os.ReadFile(claudeFile)
	if err != nil {
		t.Fatalf("read .claude.json after explicit turn: %v", err)
	}
	if !strings.Contains(string(claudeAfterExplicit), filepath.Base(explicitWork)) {
		t.Errorf("explicit room turn did not preseed .claude.json for %s: %s", explicitWork, string(claudeAfterExplicit))
	}
	if _, err := os.Stat(filepath.Join(explicitWork, "opencode.json")); err != nil {
		t.Errorf("explicit room warm turn did not preseed opencode.json: %v", err)
	}

	// Phase 4: direct chats (1:1 DM) retain their startup rules (NoTrust=false).
	dmWork := t.TempDir()
	res, err := chat.Invoke(context.Background(), chat.Options{
		Agent:       "claude",
		Instruction: "direct chat turn",
		Full:        true,
		Cwd:         dmWork,
		PTY:         true,
		ReadOnly:    true,
	}, nil)
	if err != nil {
		t.Fatalf("direct chat claude turn: %v (out=%q)", err, res.Output)
	}
	claudeAfterDM, err := os.ReadFile(claudeFile)
	if err != nil {
		t.Fatalf("read .claude.json after direct chat: %v", err)
	}
	if !strings.Contains(string(claudeAfterDM), filepath.Base(dmWork)) {
		t.Errorf("direct chat turn did not preseed .claude.json for %s: %s", dmWork, string(claudeAfterDM))
	}
}

func writePermissionStandIn(t *testing.T, dir, name, traceFile, promptBody string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := `#!/bin/sh
stty -echo -icanon min 1 time 0 2>/dev/null || true
echo "PROMPTED" >> ` + shellQuote(traceFile) + `
printf '%s' ` + shellQuote(promptBody) + `
key=$(dd bs=1 count=1 2>/dev/null || true)
if [ -n "$key" ]; then
  echo "ACCEPTED:$key" >> ` + shellQuote(traceFile) + `
  printf 'SHOULD_NOT_ACCEPT\r\n'
fi
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// A-256: When a group participant needs permission the turn ends without
// accepting the prompt. The conversation shows "NAME did not answer (needs
// your permission first)" and the other participants can still answer.
func TestGroupPermissionStopsTurn(t *testing.T) {
	cases := []struct {
		name           string
		disableSteer   bool
		promptBody     string
		sensitiveToken string
	}{
		{
			name:         "warm_session_trust_prompt",
			disableSteer: false,
			promptBody: "Quick safety check: Do you trust the files in /private/secret-trust-leak-9911/repo?\r\n" +
				"  1. Yes, I trust this folder\r\n" +
				"❯ 2. No, exit\r\n",
			sensitiveToken: "secret-trust-leak-9911",
		},
		{
			name:         "oneshot_pty_trust_prompt",
			disableSteer: true,
			promptBody: "Quick safety check: Do you trust the files in /private/secret-oneshot-leak-7733/repo?\r\n" +
				"  1. Yes, I trust this folder\r\n" +
				"❯ 2. No, exit\r\n",
			sensitiveToken: "secret-oneshot-leak-7733",
		},
		{
			name:         "approval_prompt_no_auto_accept",
			disableSteer: false,
			promptBody: "Do you want to allow running /private/secret-cmd-leak-4422?\r\n" +
				"  1. Allow once\r\n" +
				"  2. Always allow\r\n" +
				"  3. Deny\r\n",
			sensitiveToken: "secret-cmd-leak-4422",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shortHome, binDir, claudeRO := setupGroupTrustStandIns(t)
			seatEverything(t)

			if tc.disableSteer {
				claudeRO.CLI.Launch.SteerExec = ""
				claudeRO.CLI.Launch.SupportsSay = false
				if err := fleet.New().SaveTool(claudeRO); err != nil {
					t.Fatal(err)
				}
			}

			traceFile := filepath.Join(t.TempDir(), "claude-perm.trace")
			claudeBin := writePermissionStandIn(t, binDir, "claude", traceFile, tc.promptBody)
			codexBin := writeGroupTrustStandIn(t, binDir, "codex")

			t.Setenv(fleet.ToolBinaryOverrideEnv("claude"), claudeBin)
			t.Setenv(fleet.ToolBinaryOverrideEnv("codex"), codexBin)

			// Exercise the full real answerPost -> answerAddress -> runTurn ->
			// invokeAgent -> chat pipeline with our synthetic stand-ins.
			oldRunner := apiRunner
			apiRunner = func() chat.Runner { return nil }
			t.Cleanup(func() { apiRunner = oldRunner })

			srv := serveTest(t)
			st := createChatRoomForTest(t, srv, "Permission stop check", []string{fixtureToB, fixtureToA}, []string{fixtureCc})
			t.Cleanup(func() { dropWarm(st.ID, "") })
			st.TurnTimeout = "15s"
			if err := st.save(); err != nil {
				t.Fatal(err)
			}

			start := time.Now()
			resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{
				"text": "Both participants please answer.",
			})
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("post: status %d (%s)", resp.StatusCode, raw)
			}
			awaitAnswers(t, &st)
			if elapsed := time.Since(start); elapsed > 12*time.Second {
				t.Errorf("turn took %s — permission prompt should stop promptly, not wait for timeout", elapsed)
			}

			// 1. Prompt was never auto-accepted and .claude.json stayed absent.
			traceBytes, err := os.ReadFile(traceFile)
			if err != nil {
				t.Fatalf("stand-in did not run or write trace: %v", err)
			}
			if strings.Contains(string(traceBytes), "ACCEPTED") {
				t.Fatalf("permission prompt was accepted automatically: trace=%q", string(traceBytes))
			}
			if _, statErr := os.Stat(filepath.Join(shortHome, ".claude.json")); !os.IsNotExist(statErr) {
				t.Errorf(".claude.json was created during permission-blocked group turn: %v", statErr)
			}

			// 2. The other participant still answered cleanly.
			otherTurns := turnsBy(t, st.ID, fixtureToA)
			if len(otherTurns) != 1 || otherTurns[0].Status != statusOK || !strings.Contains(otherTurns[0].Text, "stand-in reply from codex") {
				t.Fatalf("other participant %s turns = %+v, want one statusOK reply", fixtureToA, otherTurns)
			}

			// 3. The blocked participant's turn ended in error without leaking text.
			blockedTurns := turnsBy(t, st.ID, fixtureToB)
			if len(blockedTurns) != 1 || blockedTurns[0].Status != statusError {
				t.Fatalf("blocked participant %s turns = %+v, want one statusError turn", fixtureToB, blockedTurns)
			}
			if blockedTurns[0].Text != "" {
				t.Errorf("blocked turn recorded non-empty text %q, want empty", blockedTurns[0].Text)
			}

			// 4. Exactly ONE room note with the exact A-256 text, no duplicate note,
			// and no sensitive details anywhere in the transcript or live view.
			wantNote := fixtureToB + " did not answer (needs your permission first)"
			allEvents := mustTranscript(t, st.ID)
			var notes []Event
			for _, e := range allEvents {
				if strings.Contains(e.Text, tc.sensitiveToken) || strings.Contains(e.Text, "Quick safety check") || strings.Contains(e.Text, "SHOULD_NOT_ACCEPT") {
					t.Errorf("sensitive prompt detail leaked into transcript event: %+v", e)
				}
				if e.Kind == "note" {
					notes = append(notes, e)
				}
			}
			if len(notes) != 1 {
				t.Fatalf("want exactly 1 room note (no duplicate), got %d: %+v", len(notes), notes)
			}
			if notes[0].Text != wantNote {
				t.Errorf("room note = %q, want %q", notes[0].Text, wantNote)
			}
			if lp, err := livePath(st.ID); err == nil {
				if liveRaw, rerr := os.ReadFile(lp); rerr == nil {
					if strings.Contains(string(liveRaw), tc.sensitiveToken) {
						t.Errorf("sensitive prompt detail leaked into live.jsonl: %s", string(liveRaw))
					}
				}
			}
		})
	}
}
