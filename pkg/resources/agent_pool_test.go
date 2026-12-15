//go:build !windows

package resources

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/weave"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

func TestPoolFakeChat(t *testing.T) {
	id := os.Getenv("POOL_TEST_CLONE")
	if id == "" {
		return
	}
	if _, err := chat.Interact(context.Background(), id, chat.InteractOptions{}); err != nil {
		t.Fatal(err)
	}
}

func fakePoolBackend(t *testing.T) poolBackend {
	home, err := os.MkdirTemp("/tmp", "pool-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	for _, k := range []string{"BASHY_AGENT", "BASHY_INSTANCE", "BASHY_INSTANCE_UUID", "BASHY_AGENT_ID", "BASHY_AGENTS_PATH", "BASHY_TOOLS_PATH", "BASHY_MODELS_PATH", "BASHY_ROOM_DIR", "BASHY_MB_DIR", "BASHY_MAILBOX_DIR", "BASHY_SPRINT_LEASE_TOKEN"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FLEET_DIR", filepath.Join(home, "fleet"))
	t.Setenv("PATH", home+":/bin:/usr/bin")
	if err := os.WriteFile(filepath.Join(home, "poolfake"), []byte("#!/bin/sh\nif [ $# -gt 1 ]; then echo PROBE_OK; exit; fi\necho '>'\nwhile read line; do echo \"$line\"; done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := fleet.New()
	if err := c.SaveTool(fleet.Tool{Name: "poolfake", Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Launch: fleet.ToolLaunch{Exec: "poolfake {model} {prompt}", SteerExec: "poolfake {model}"}}}); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveModel(fleet.Model{Name: "fakemodel", Kind: fleet.ModelKindLocal, Provider: "fake", Band: 4}); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveAgent(fleet.Agent{Name: "fixture", Tool: "poolfake", Model: "fakemodel"}); err != nil {
		t.Fatal(err)
	}
	b := poolBackend{command: func(id string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestPoolFakeChat$")
		cmd.Env = append(os.Environ(), "POOL_TEST_CLONE="+id)
		cmd.Stderr = os.Stderr
		cmd.Stdout = os.Stderr
		return cmd
	}}
	return b
}
func TestPoolBackgroundPTY(t *testing.T) {
	b := fakePoolBackend(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, err := b.Start(ctx, dispatch.Agent{Name: "fixture", Tool: "poolfake", Model: "fakemodel", Band: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := b.Stop(context.Background(), s); err != nil {
			t.Error(err)
		}
	}()
	card, ok, err := room.Find(s.ID)
	if !ok || err != nil || card.LogPath == "" || !chat.SteerableCard(card) {
		t.Fatalf("missing attachable session: %+v %v", card, err)
	}
	if err := b.Probe(ctx, s); err != nil {
		t.Fatal(err)
	}
}

// The installed bashy runs chat as a child of the process the pool launches.
// The session is then held by the child: Start must adopt it, and Stop must
// end it.
func TestPoolBackgroundLauncherChild(t *testing.T) {
	b := fakePoolBackend(t)
	inner := b.command
	b.command = func(id string) *exec.Cmd {
		c := inner(id)
		cmd := exec.Command("/bin/sh", "-c", `"$@"; exit $?`, "sh")
		cmd.Args = append(cmd.Args, c.Args...)
		cmd.Env, cmd.Stderr, cmd.Stdout = c.Env, c.Stderr, c.Stdout
		return cmd
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, err := b.Start(ctx, dispatch.Agent{Name: "fixture", Tool: "poolfake", Model: "fakemodel", Band: 4})
	if err != nil {
		t.Fatal(err)
	}
	card, ok, err := room.Find(s.ID)
	if !ok || err != nil || card.PID != s.PID {
		t.Fatalf("session does not name its holder: %+v %+v %v", s, card, err)
	}
	if err := b.Probe(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(context.Background(), s); err != nil || room.PidAlive(s.PID) {
		t.Fatalf("holder survived stop: %v", err)
	}
}

func TestSprintBandHandoffPTY(t *testing.T) {
	t.Run("end", func(t *testing.T) { exerciseBandHandoff(t, false) })
	t.Run("handback", func(t *testing.T) { exerciseBandHandoff(t, true) })
}
func exerciseBandHandoff(t *testing.T, handback bool) {
	b := fakePoolBackend(t)
	home := os.Getenv("HOME")
	t.Chdir(home)
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_COORD_DIR", filepath.Join(home, "coord"))
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_AGENTIC", "")
	t.Setenv("WEAVE_CONDUCTOR", "fixture")
	if err := room.Join(room.Card{ID: "fixture", Nick: "fixture", PID: os.Getpid(), Mode: "interactive", Caps: []string{"steer-inbox:review-inbox"}}); err != nil {
		t.Fatal(err)
	}
	defer room.Leave("fixture")
	p := &agentpool.Pool{Dir: home, Backend: b, Agents: []dispatch.Agent{{Name: "fixture", Tool: "poolfake", Model: "fakemodel", Band: 4}}, Host: agentpool.Host{Measured: true, CPU: 4, MemoryBytes: 4 << 30, DiskBytes: 4 << 30}}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"bindings":["fixture"],"vendors":{"poolfake":{"min":1,"max":2}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := p.Reconcile(t.Context())
	if err != nil || len(first.Sessions) != 1 {
		t.Fatal(first, err)
	}
	defer func() {
		cards, _ := room.Members()
		for _, c := range cards {
			if strings.HasPrefix(c.ID, "pool-") {
				if ident, err := LookupProcessIdentity(context.Background(), c.PID); err == nil {
					_ = b.Stop(context.Background(), agentpool.Session{PID: c.PID, StartID: ident.StartID, ID: c.ID, Agent: p.Agents[0]})
				}
			}
		}
	}()
	run := func(args ...string) string {
		t.Helper()
		cmd := weave.NewSprintCmd(weave.WithSprintPool(func(context.Context) (*agentpool.Pool, error) { return p, nil }))
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out.String())
		}
		return out.String()
	}
	run("add", "sandbox", "--primary-goal", "exercise pool", "--spec", "fixture.md")
	run("start", "1", "--owner", "fixture", "--for", "1h")
	original := first.Sessions[0]
	out := run("handoff", "1", "--to", "band:L4", "--reviewer", "fixture", "-m", "verify sandbox")
	if !strings.Contains(out, original.ID) || strings.Contains(out, "sent by mb") {
		t.Fatal(out)
	}
	card, _, _ := room.Find(original.ID)
	deadline := time.Now().Add(12 * time.Second)
	for {
		data, _ := os.ReadFile(card.LogPath)
		if bytes.Contains(data, []byte("verify sandbox")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("brief never reached fake PTY: %s", data)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if handback {
		t.Setenv("WEAVE_CONDUCTOR", original.ID)
		run("take", "1", "--owner", original.ID)
		run("handoff", "1", "--to", "fixture", "-m", "ready for review")
	} else {
		run("take", "1", "--owner", "fixture")
		run("end", "1", "--no-scorecard")
	}
	var state agentpool.Status
	data, err := os.ReadFile(filepath.Join(home, "state.json"))
	if err != nil || json.Unmarshal(data, &state) != nil || len(state.Sessions) != 1 || state.Sessions[0].ID == original.ID || state.Sessions[0].Lease != "" || room.PidAlive(original.PID) {
		t.Fatalf("not recycled: %s %v", data, err)
	}
	if err := b.Stop(t.Context(), state.Sessions[0]); err != nil {
		t.Error(err)
	}
}
