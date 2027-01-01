//go:build !windows

package chat

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

// Run the recovery command against a local stand-in and deliver a message
// through the interactive session while the one-shot is still on the board.
func TestReachableRoleCommand(t *testing.T) {
	pinCatalog(t)
	isolateRoom(t)
	setTestHome(t, t.TempDir())
	t.Setenv("BASHY_HOME", shortTempDir(t))
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("BASHY_CHAT_INBOX", "off")
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	t.Setenv("BASHY_FIX", "off")
	dir := t.TempDir()
	bin := filepath.Join(dir, "fixture-agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '>'\nIFS= read -r line\nprintf '%s' \"$line\" > received\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cat := newCatalog()
	tool, _ := cat.Tool("codex")
	tool.CLI.Managed = nil
	tool.CLI.Binary = bin
	tool.CLI.Launch.SteerExec = bin + " --model {model}"
	tool.CLI.Launch.Auth = fleet.ToolAuth{}
	if err := cat.SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "fern", Tool: "codex", Model: "test-model"}); err != nil {
		t.Fatal(err)
	}
	if err := room.Join(room.Card{ID: "oneshot-123", Member: "fern", Mode: "oneshot", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	err := bus.CheckRoleSession("fern")
	if err == nil {
		t.Fatal("one-shot accepted")
	}
	_, args, ok := strings.Cut(err.Error(), "bashy chat ")
	if !ok {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := NewChatCmd()
	var log bytes.Buffer
	cmd.SetErr(&log)
	cmd.SetOut(&log)
	cmd.SetArgs(append(strings.Fields(args), "--cwd", dir))
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()
	var sent bool
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case err := <-done:
			got, _ := os.ReadFile(filepath.Join(dir, "received"))
			if err != nil || !sent || !strings.Contains(string(got), "garden") {
				t.Fatalf("message %q, command %v, log %s", got, err, log.String())
			}
			return
		case <-poll.C:
			if sent {
				continue
			}
			cards, _ := room.PeekMembers()
			for _, c := range cards {
				if c.Mode == "interactive" && c.Nick == "fern" && c.CtlSock != "" && bus.CheckRoleSession("fern") == nil {
					if _, err := steerCard(c, "owner", "garden", steerSystemSend, nil); err == nil {
						sent = true
						poll.Stop()
						break
					}
				}
			}
		}
	}
}
