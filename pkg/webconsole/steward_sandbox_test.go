//go:build verifydom && meetspa

package webconsole

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/board"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/weave"
)

// The fake supervisor chooses the commands. The sprint store, delivery to
// the manager and the work panel all use the same paths as a real handoff.
type stewardSandbox struct {
	home string
}

func newStewardSandbox(t *testing.T) *stewardSandbox {
	t.Helper()
	s := &stewardSandbox{home: t.TempDir()}
	for _, key := range []string{"HOME", "USERPROFILE", "BASHY_HOME"} {
		t.Setenv(key, s.home)
	}
	for _, key := range []string{"BASHY_ROOM_DIR", "BASHY_MEET_DIR", "BASHY_MB_DIR", "BASHY_SPRINT_DIR", "BASHY_COORD_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	for _, key := range []string{"BASHY_PRINCIPAL", "BASHY_AGENT_ID", "BASHY_AGENT", "BASHY_INSTANCE_UUID", "BASHY_SESSION_CLAIM", "BASHY_SPRINT_LEASE_TOKEN"} {
		t.Setenv(key, "")
	}
	t.Setenv("BASHY_SPRINT_ENFORCE", "should")
	t.Setenv("WEAVE_CONDUCTOR", "planner")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(s.home, ".config"))
	t.Chdir(t.TempDir())
	if out, err := exec.CommandContext(t.Context(), "git", "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("init sandbox: %v: %s", err, out)
	}
	agents := filepath.Join(s.home, ".config", "bashy", "agents")
	t.Setenv("BASHY_FLEET_DIR", filepath.Dir(agents))
	t.Setenv("BASHY_AGENTS_DIR", agents)
	if err := os.MkdirAll(agents, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"planner", "builder", "lead"} {
		body := "name: " + name + "\nkind: agent\ntool: claude\nmodel: opus5\n"
		if err := os.WriteFile(filepath.Join(agents, name+".yaml"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		sock := ""
		if name == "planner" {
			sock = filepath.Join(s.home, "planner.sock")
		}
		if err := room.Join(room.Card{
			CtlSock: sock,
			ID:      name, Nick: name, PID: os.Getpid(), Tool: "claude", Model: "opus5", Binding: "claude:opus5",
			Mode: "weave", Role: "conductor", Caps: []string{room.CapInboxDelivery},
			Joined: time.Now().UTC().Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { room.Leave(name) })
	}
	s.run(t, "add", "Sandbox sprint", "--primary-goal", "Deliver the requested change", "--spec", "docs/test-plan.md")
	if b := s.load(t); b.Sprints[0].Column != "backlog" {
		t.Fatalf("expected backlog sprint, got %v", b.Sprints[0])
	}
	return s
}

func (s *stewardSandbox) run(t *testing.T, args ...string) {
	t.Helper()
	cmd := weave.NewSprintCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("sprint %v: %v: %s", args, err, out.String())
	}
}

func (s *stewardSandbox) load(t *testing.T) *board.Board {
	t.Helper()
	b := &board.Board{GeneratedAt: time.Now().UTC()}
	if err := board.NewSprintSource().Load(t.Context(), b, board.Options{Now: b.GeneratedAt}); err != nil {
		t.Fatal(err)
	}
	if len(b.Sprints) != 1 || b.Sprints[0].ID != 1 {
		t.Fatalf("expected only sandbox sprint #1, got %v", b.Sprints)
	}
	return b
}

func (s *stewardSandbox) handoff(t *testing.T) {
	t.Helper()
	// The steward coordinates: it cannot manage the sprint itself.
	var refusal bytes.Buffer
	own := weave.NewSprintCmd()
	own.SetOut(&refusal)
	own.SetErr(&refusal)
	own.SetArgs([]string{"start", "1", "--owner", "planner", "--for", "1h"})
	if err := own.ExecuteContext(t.Context()); err == nil || !strings.Contains(refusal.String(), "the steward coordinates this work") {
		t.Fatalf("steward as manager: %v: %s", err, refusal.String())
	}
	if card := s.load(t).Sprints[0]; card.Column != "backlog" || card.LeaseHolder != "" {
		t.Fatalf("a refused start changed sprint #1: %+v", card)
	}
	t.Setenv("WEAVE_CONDUCTOR", "lead")
	s.run(t, "start", "1", "--owner", "lead", "--for", "1h")
	s.run(t, "handoff", "1", "--to", "builder", "--reviewer", "lead", "-m", "Implement the requested change")
	card := s.load(t).Sprints[0]
	if card.Reviewer != "lead" || card.LeaseHolder != "" || !strings.HasPrefix(card.Continuity, "to builder: Implement the requested change") {
		t.Fatalf("handoff missing from sprint #1: %+v", card)
	}
	t.Logf("sprint #%d handed off to builder, reviewer %s, lease released", card.ID, card.Reviewer)
}

func (s *stewardSandbox) work(t *testing.T) board.PanelView {
	t.Helper()
	for _, panel := range board.DefaultPanels().Build(s.load(t)) {
		if panel.ID == "work" {
			return panel
		}
	}
	t.Fatal("work panel missing")
	return board.PanelView{}
}
