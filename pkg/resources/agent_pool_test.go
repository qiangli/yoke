//go:build !windows

package resources

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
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

func TestPoolBackgroundPTY(t *testing.T) {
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
	if err := os.WriteFile(filepath.Join(home, "poolfake"), []byte("#!/bin/sh\nif [ $# -gt 1 ]; then echo PROBE_OK; exit; fi\necho ready\nwhile read line; do echo \"$line\"; done\n"), 0700); err != nil {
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
