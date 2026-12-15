//go:build !windows

package team_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/creack/pty/v2"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

func TestAssistantTakeover(t *testing.T) {
	const steward, stored = "fake-steward", "stored-assistant"
	path := team.SandboxSteward(t, steward)
	for _, key := range []string{"BASHY_ASK_DIR", "BASHY_STEWARD_DIR", "BASHY_SPRINT_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	for _, key := range []string{"BASHY_SPRINT", "BASHY_ASSISTANT_TAKEOVER", "BASHY_ASSISTANT_IDLE", "BASHY_SESSION_CLAIM"} {
		t.Setenv(key, "")
	}
	store := fleet.NewInstanceStore(t.TempDir())
	old := bus.InstanceStoreFn
	bus.InstanceStoreFn = func() *fleet.InstanceStore { return store }
	t.Cleanup(func() { bus.InstanceStoreFn = old })
	master, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer tty.Close()
	run := func(in io.Reader, args ...string) string {
		t.Helper()
		cmd := team.NewTeamCmd()
		var out bytes.Buffer
		cmd.SetIn(in)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		if in != tty && args[0] == "take" {
			if err == nil || !strings.Contains(err.Error(), "bashy team assign assistant --to NAME") {
				t.Fatalf("unattended takeover: %v", err)
			}
		} else if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}
	run(nil, "assign", "assistant", "--to", stored)
	openSession := func(name string) fleet.Instance {
		t.Helper()
		inst, err := store.Open(fleet.Family{Name: name, Display: name, Policy: fleet.PolicySingle, Bindings: []string{"claude:opus5.5"}}, fleet.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		session := bus.HashSessionClaim(inst.UUID)
		if _, err := principal.ClaimInstanceIn(store, inst, principal.InstanceClaim{Session: session, OwnerPID: os.Getpid(), Mode: "interactive"}, true); err != nil {
			t.Fatal(err)
		}
		return inst
	}
	inst := openSession("fixture")
	asSession := func(inst fleet.Instance) {
		t.Setenv("BASHY_PRINCIPAL", principal.InstanceURN(inst.UUID))
		t.Setenv("BASHY_INSTANCE", inst.UUID)
		t.Setenv("BASHY_AGENT", "")
		t.Setenv("BASHY_SESSION_CLAIM", bus.HashSessionClaim(inst.UUID))
	}
	asSession(inst)
	run(strings.NewReader("assistant\n"), "take", "assistant")
	take := func(args ...string) {
		t.Helper()
		if _, err := io.WriteString(master, "assistant\n"); err != nil {
			t.Fatal(err)
		}
		run(tty, append([]string{"take", "assistant"}, args...)...)
	}
	take()
	for _, out := range []string{run(nil, "chain", "--from", "steward"), run(nil, "show")} {
		for _, want := range []string{inst.MailAddress(), "interactive session", "previous " + stored, "expires "} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in %s", want, out)
			}
		}
	}
	if got, ok := bus.RoleHolderFor("assistant"); !ok || got != inst.MailAddress() {
		t.Fatalf("assistant reports addressed to %q", got)
	}
	notices := func(to, body string) int {
		t.Helper()
		events, err := room.Timeline(0)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range events {
			if e.Type == room.EventNotify && e.To == to && strings.Contains(e.Body, body) {
				n++
			}
		}
		return n
	}
	for _, to := range []string{stored, steward} {
		if n := notices(to, inst.MailAddress()); n != 1 {
			t.Fatalf("%s got %d takeover notices", to, n)
		}
	}
	t.Setenv("BASHY_INSTANCE", "")
	t.Setenv("BASHY_SESSION_CLAIM", "")
	t.Setenv("BASHY_AGENT", steward)
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/"+steward+"@test-owner")
	raise := func(title string, risk ...string) ask.Request {
		t.Helper()
		req, err := ask.RaiseNeed(ask.NeedSpec{Kind: "decision", Title: title, FromRole: "steward", Risk: risk})
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	ordinary := raise("Choose a label")
	if n := ordinary.Approval.Need; n.CurrentLink != "assistant" || n.Holder != inst.MailAddress() || notices(inst.MailAddress(), ordinary.ID) != 1 {
		t.Fatalf("ordinary request: %+v", n.RequestRoute)
	}
	risky := raise("Ship a change", "deploy")
	if n := risky.Approval.Need; n.CurrentLink != "owner" || n.Holder != "test-owner" {
		t.Fatalf("deploy: %+v", n.RequestRoute)
	}
	asSession(inst)
	allow := func(id string) error {
		_, err := ask.Decide(id, ask.Decision{Verdict: ask.VerdictAllow}, ask.DecideOpts{})
		return err
	}
	if err := allow(risky.ID); err == nil {
		t.Fatal("assistant allowed deploy")
	}
	if err := allow(ordinary.ID); err != nil {
		t.Fatal(err)
	}
	if d, ok := ask.LoadDecision(ordinary.ID); !ok || d.By != inst.MailAddress() || d.OnBehalfOf != "test-owner" || d.Via != ask.ViaAgent {
		t.Fatalf("decision: %+v", d)
	}
	restored := func() {
		t.Helper()
		if out := run(nil, "chain", "--from", "steward"); !strings.Contains(out, "assistant: "+stored+" (") || strings.Contains(out, "interactive session") {
			t.Fatal(out)
		}
	}
	run(nil, "vacate", "assistant")
	restored()
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "settings.json"), []byte(`{"enabled":false,"idle":"1h"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_ASSISTANT_TAKEOVER", "true")
	t.Setenv("BASHY_ASSISTANT_IDLE", "1m")
	take("--idle", "1ns")
	restored()
	take()
	// A second session of the same tool displaces the first only while live.
	other := openSession("second")
	asSession(other)
	take()
	if got, _ := bus.RoleHolderFor("assistant"); got != other.MailAddress() {
		t.Fatalf("second takeover: %q", got)
	}
	principal.ReleaseInstance(other, bus.HashSessionClaim(other.UUID))
	if got, _ := bus.RoleHolderFor("assistant"); got != inst.MailAddress() {
		t.Fatalf("return to first session: %q", got)
	}
	principal.ReleaseInstance(inst, bus.HashSessionClaim(inst.UUID))
	restored()
	var record struct {
		History []string `json:"assistant_history"`
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &record); err != nil || len(record.History) != 8 {
		t.Fatalf("take/return history: %v %v", record, err)
	}
}
