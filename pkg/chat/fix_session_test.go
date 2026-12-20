//go:build !windows

package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/binmgr"
	"github.com/qiangli/yoke/pkg/fleet"
)

func TestInteractiveFixHandoff(t *testing.T) {
	for _, tc := range []struct {
		name, screen                   string
		code                           int
		launchFail, off, handoff, hint bool
	}{
		{"vendor-status", "Worked for 2m 18s", 37, false, false, true, true},
		{"structured-turn", `{"type":"turn.completed"}`, 19, false, false, true, true},
		{"launch-failed", "", 127, true, false, true, true},
		{"hangup", "welcome", 129, false, false, false, true},
		{"interrupt", "welcome", 130, false, false, false, true},
		{"terminate", "welcome", 143, false, false, false, true},
		{"normal", "Worked for 2m 18s", 0, false, false, false, false},
		{"opened-and-closed", "welcome", 0, false, false, false, true},
		{"no-turn", "Error: Unexpected server error.", 37, false, false, true, true},
		{"disabled", "Worked for 2m 18s", 37, false, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinCatalog(t)
			isolateRoom(t)
			setTestHome(t, t.TempDir())
			t.Setenv("BASHY_HOME", shortTempDir(t))
			t.Setenv("BASHY_FEEDBACK", "on")
			t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
			t.Setenv("BASHY_CHAT_INBOX", "off")
			t.Setenv("TMUX_PANE", "")
			t.Setenv("TERM_SESSION_ID", "test-terminal")
			t.Setenv("BASHY_FIX", "on")
			if tc.off {
				t.Setenv("BASHY_FIX", "off")
			}
			dir := t.TempDir()
			self := filepath.Join(dir, "bashy")
			trace := filepath.Join(dir, "calls")
			t.Setenv("FIX_TRACE", trace)
			if err := os.WriteFile(self, []byte("#!/bin/sh\necho \"$*\" >> \"$FIX_TRACE\"\necho 'disk free 0 bytes'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("BASHY_SELF", self)
			bin := filepath.Join(dir, "codex")
			body := "#!/bin/sh\necho 'Bearer fixture-value-for-redaction'\necho '" + tc.screen + "'\nexit " + fmt.Sprint(tc.code) + "\n"
			if tc.launchFail {
				body = "#!/missing-s1-interpreter\n"
			}
			if err := os.WriteFile(bin, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			tool, _ := newCatalog().Tool("codex")
			tool.CLI.Managed = nil
			tool.CLI.Binary = bin
			tool.CLI.Launch.SteerExec = bin
			tool.CLI.Launch.Auth = fleet.ToolAuth{}
			if err := newCatalog().SaveTool(tool); err != nil {
				t.Fatal(err)
			}
			var status bytes.Buffer
			cmd := NewChatCmd()
			cmd.SetErr(&status)
			cmd.SetOut(&status)
			cmd.SetArgs([]string{"-i", "--agent", "codex", "--cwd", dir})
			err := cmd.Execute()
			data, _ := os.ReadFile(trace)
			if ExitCode(err) != tc.code || strings.Count(string(data), "fix --session ") != btoi(tc.handoff) || strings.Contains(status.String(), "bashy fix --session") != tc.hint {
				t.Errorf("exit=%d err=%v calls=%q status=%s", ExitCode(err), err, data, &status)
			}
			if tc.name == "no-turn" {
				before, _, ok := strings.Cut(status.String(), "Requesting a repair")
				if !ok || !strings.Contains(before, "chat: codex exited with status 37\n"+tc.screen) || strings.Contains(before, "fixture-value-for-redaction") {
					t.Errorf("missing sanitized failure before repair: %q", before)
				}
			}
			binding, report, readErr := ReadFixSession("")
			if !tc.hint {
				if len(data) != 0 || readErr == nil {
					t.Fatalf("completed session ran %q or saved evidence (read error %v)", data, readErr)
				}
				return
			}
			if readErr != nil || binding != "codex" {
				t.Fatalf("read terminal session: %q, %v", binding, readErr)
			}
			for _, want := range []string{"disk free 0 bytes", "Failed commands:", "binary override: true", "Launch:", "Pin:", fmt.Sprintf("Exit status: %d", tc.code), tc.screen} {
				if !strings.Contains(report, want) {
					t.Errorf("missing %q in report %s", want, report)
				}
			}
			if strings.Contains(report, "fixture-value-for-redaction") {
				t.Fatal("stored raw credential")
			}
			t.Setenv("TERM_SESSION_ID", "other-terminal")
			if _, _, err := ReadFixSession(""); err == nil {
				t.Fatal("last session leaked across terminals")
			}
			if tc.handoff {
				_, after, _ := strings.Cut(string(data), "fix --session ")
				_, explicit, err := ReadFixSession(strings.TrimSpace(after))
				if err != nil || explicit != report {
					t.Fatalf("explicit session: %v", err)
				}
			}
			records, _ := filepath.Glob(filepath.Join(os.Getenv("BASHY_HOME"), "feedback", "outbox", "*.json"))
			if len(records) != btoi(tc.code != 0) {
				t.Fatalf("feedback records=%d", len(records))
			}
			if len(records) > 0 {
				b, err := os.ReadFile(records[0])
				if err != nil || !bytes.Contains(b, []byte(`"class":"self-heal"`)) {
					t.Fatalf("feedback=%s err=%v", b, err)
				}
			}
		})
	}
}
func btoi(v bool) int {
	if v {
		return 1
	}
	return 0
}

func TestFixUnwritableSessionStreamsEvidence(t *testing.T) {
	pinCatalog(t)
	setTestHome(t, t.TempDir())
	t.Setenv("BASHY_FEEDBACK", "off")
	t.Setenv("BASHY_FIX", "on")
	root, err := bashyDir("sessions")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fix"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	self := filepath.Join(dir, "bashy")
	out := filepath.Join(dir, "evidence")
	t.Setenv("BASHY_SELF", self)
	t.Setenv("FIX_OUTPUT", out)
	if err := os.WriteFile(self, []byte("#!/bin/sh\ncase \"$*\" in 'fix --file -') cat > \"$FIX_OUTPUT\" ;; *) echo 'disk free 0 bytes' ;; esac\n"), 0700); err != nil {
		t.Fatal(err)
	}
	s := newFixSession("codex")
	s.finish(context.Background(), 127, fmt.Errorf("launch failed"), new(bytes.Buffer))
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var ev FixEvidence
	if err := json.Unmarshal(data, &ev); err != nil || ev.Binding != "codex" || !strings.Contains(ev.Report, "disk free 0 bytes") {
		t.Fatalf("evidence=%q err=%v", data, err)
	}
}

func TestOpenCodeSessionDatabaseCause(t *testing.T) {
	dir := t.TempDir()
	logDir := filepath.Join(dir, "opencode", "log")
	if err := os.MkdirAll(logDir, 0700); err != nil {
		t.Fatal(err)
	}
	s := newFixSession("opencode")
	s.launch = Launch{ToolName: "opencode", ManagedTool: &binmgr.Tool{Name: "opencode"}, Env: []string{"XDG_DATA_HOME=" + dir}}
	screen := filepath.Join(dir, "screen")
	if err := os.WriteFile(screen, []byte("Error: Unexpected server error."), 0600); err != nil {
		t.Fatal(err)
	}
	const cause = "SQLiteError: no such column: project_id"
	log := fmt.Sprintf("timestamp=%s level=ERROR run=abc message=failed error=%q cause=private-stack\n", time.Now().UTC().Format(time.RFC3339Nano), cause)
	if err := os.WriteFile(filepath.Join(logDir, "opencode.log"), []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	s.capture(screen, "")
	if !strings.Contains(s.screen, cause) || strings.Contains(s.screen, "private-stack") {
		t.Fatal("missing scoped database cause")
	}
	s.start = time.Now().Add(time.Minute)
	s.capture(screen, "")
	if strings.Contains(s.screen, cause) {
		t.Fatal("reported a previous session")
	}
}
