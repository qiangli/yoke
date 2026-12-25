// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package agentpool

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
)

// A-139: fleet pool unbind MEMBER takes name, nick or id like bind; refused
// while that member is working, naming the release command that ends it.
func TestPoolUnbind(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", home)

	cat := fleet.New()
	if err := cat.SaveAgent(fleet.Agent{Name: "yara-worker", Nick: "Yara", Tool: "claude", Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	settings(t, &Pool{Dir: dir}, `{"bindings":[],"yolo":true,"vendors":{"claude":{"min":0,"max":2}}}`)
	fb := &fakeBackend{procs: map[string]*exec.Cmd{}}
	t.Cleanup(func() {
		for _, cmd := range fb.procs {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	p := &Pool{
		Dir:     dir,
		Backend: fb,
		Agents:  []dispatch.Agent{{Name: "yara-worker", MemberID: "m-yara", Nick: "Yara", Tool: "claude", Model: "m1", Band: 4}},
		Host:    Host{MemoryBytes: 1 << 32, DiskBytes: 1 << 32, CPU: 4, Measured: true},
	}
	ctx := context.Background()

	// Bind by nick, verify present, unbind by name when free.
	if _, err := p.Bind(ctx, "Yara"); err != nil {
		t.Fatalf("Bind by nick: %v", err)
	}
	bindings, _, err := p.Inventory()
	if err != nil || len(bindings) != 1 || bindings[0] != "yara-worker" {
		t.Fatalf("expected yara-worker bound, got %v (err=%v)", bindings, err)
	}
	if _, err := p.Unbind(ctx, "yara-worker"); err != nil {
		t.Fatalf("Unbind free member: %v", err)
	}
	bindings, _, err = p.Inventory()
	if err != nil || len(bindings) != 0 {
		t.Fatalf("expected empty bindings after unbind, got %v (err=%v)", bindings, err)
	}

	// Re-bind, lease with --task, refuse unbind while working (naming release).
	if _, err := p.Bind(ctx, "yara-worker"); err != nil {
		t.Fatal(err)
	}
	sess, err := p.Lease(ctx, Request{Member: "Yara", Role: "worker", Repo: t.TempDir(), Task: "Draft release notes"})
	if err != nil {
		t.Fatalf("Lease: %v", err)
	}
	if sess.Request == nil || sess.Request.Task != "Draft release notes" {
		t.Fatalf("expected task preserved on leased session, got %+v", sess.Request)
	}
	_, uerr := p.Unbind(ctx, "Yara")
	if uerr == nil || !strings.Contains(uerr.Error(), "release") {
		t.Fatalf("expected unbind refusal naming release while working, got %v", uerr)
	}

	// StopMember ends the lease through Release; then Unbind succeeds.
	if _, err := p.StopMember(ctx, "Yara"); err != nil {
		t.Fatalf("StopMember: %v", err)
	}
	if _, err := p.Unbind(ctx, "Yara"); err != nil {
		t.Fatalf("Unbind after stop: %v", err)
	}
}
