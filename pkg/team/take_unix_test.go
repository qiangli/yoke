//go:build !windows

package team_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/creack/pty"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

func takeoverSandbox(t *testing.T, steward string) (string, *fleet.InstanceStore) {
	t.Helper()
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
	return path, store
}

func TestAssistantTakeover(t *testing.T) {
	const steward, stored = "fake-steward", "stored-assistant"
	path, store := takeoverSandbox(t, steward)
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
	if err := json.Unmarshal(data, &record); err != nil || len(record.History) != 8 || !strings.Contains(record.History[0], "typed terminal confirmation, audit grade") {
		t.Fatalf("take/return history: %v %v", record, err)
	}
}

// A person's own vendor session (Sprint 884): bashy did not launch it, so it
// has no instance, and its commands have no terminal. It takes the seat on the
// person's recorded words and holds it while its harness process lives.
func TestAssistantTakeoverFromOwnVendorSession(t *testing.T) {
	const steward, stored, words = "fake-steward", "stored-assistant", "take the assistant seat for me"
	path, store := takeoverSandbox(t, steward)
	run := func(args ...string) (string, error) {
		t.Helper()
		cmd := team.NewTeamCmd()
		var out bytes.Buffer
		cmd.SetIn(strings.NewReader(""))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	if _, err := run("assign", "assistant", "--to", stored); err != nil {
		t.Fatal(err)
	}
	harness := exec.Command("sleep", "300")
	if err := harness.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = harness.Process.Kill(); _ = harness.Wait() })
	detect, claim, process := bus.DetectHarness, bus.CurrentSessionClaim, bus.HarnessProcess
	t.Cleanup(func() { bus.DetectHarness, bus.CurrentSessionClaim, bus.HarnessProcess = detect, claim, process })
	bus.DetectHarness = func() (string, bool) { return "fixture-tool", true }
	bus.CurrentSessionClaim = func(name string) string {
		if name == "fixture-tool" {
			return "vendor-session-1"
		}
		return ""
	}
	bus.HarnessProcess = func(string) (int, bool) { return harness.Process.Pid, true }
	oldDetect := principal.DetectAgentTool
	principal.DetectAgentTool = bus.DetectHarness
	t.Cleanup(func() { principal.DetectAgentTool = oldDetect })
	for _, key := range []string{"BASHY_PRINCIPAL", "BASHY_INSTANCE_UUID", bus.AdHocIdentityEnv} {
		t.Setenv(key, "")
	}
	if _, err := run("take", "assistant"); err == nil || !strings.Contains(err.Error(), "--on-instruction") {
		t.Fatalf("no terminal and no words: %v", err)
	}
	if instances, err := store.List(); err != nil || len(instances) != 0 {
		t.Fatalf("unconfirmed attempt registered an instance: %v %v", instances, err)
	}
	if out, err := run("take", "assistant", "--on-instruction", words); err != nil {
		t.Fatalf("take on instruction: %v\n%s", err, out)
	}
	instances, err := store.List()
	if err != nil || len(instances) != 1 {
		t.Fatalf("vendor instance: %v %v", instances, err)
	}
	card, ok := principal.InstanceOwner(instances[0])
	if !ok || card.OwnerPID != harness.Process.Pid || card.SessionClaim != bus.HashSessionClaim("vendor-session-1") {
		t.Fatalf("vendor session owner: %+v", card)
	}
	holder := instances[0].MailAddress()
	if out, err := run("chain", "--from", "steward"); err != nil || !strings.Contains(out, holder) || !strings.Contains(out, "interactive session") {
		t.Fatalf("chain does not name the session: %v %s", err, out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		History []string `json:"assistant_history"`
	}
	if err := json.Unmarshal(data, &record); err != nil || len(record.History) != 1 || !strings.Contains(record.History[0], `on instruction "`+words+`", audit grade`) {
		t.Fatalf("words not recorded: %v %v", err, record)
	}
	if _, ok := principal.SelfInstanceUUID(); ok {
		t.Fatal("take leaked its identity to the next command")
	}
	// A named launcher principal can also arrive without an instance.
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/worker")
	if _, err := run("take", "assistant", "--on-instruction", words); err == nil || !strings.Contains(err.Error(), "bashy team chain") {
		t.Fatalf("named worker on instruction: %v", err)
	}
	worker, err := store.Open(fleet.Family{Name: "worker", Display: "worker", Policy: fleet.PolicySingle, Bindings: []string{"claude:opus5.5"}}, fleet.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	session := bus.HashSessionClaim(worker.UUID)
	if _, err := principal.ClaimInstanceIn(store, worker, principal.InstanceClaim{Session: session, OwnerPID: os.Getpid(), Mode: "headless"}, true); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_SESSION_CLAIM", session)
	t.Setenv("BASHY_PRINCIPAL", principal.InstanceURN(worker.UUID))
	t.Setenv("BASHY_INSTANCE", worker.UUID)
	t.Setenv("BASHY_AGENT", "")
	if _, err := run("take", "assistant", "--on-instruction", words); err == nil || !strings.Contains(err.Error(), "bashy team chain") {
		t.Fatalf("launched worker on instruction: %v", err)
	}
	if got, _ := bus.RoleHolderFor("assistant"); got != holder {
		t.Fatalf("refused worker moved the seat to %q", got)
	}
	t.Setenv("BASHY_INSTANCE", "")
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_AGENT", "owner-session")
	t.Setenv("BASHY_SESSION_CLAIM", "")
	if _, err := run("take", "assistant", "--on-instruction", words); err != nil {
		t.Fatal(err)
	}
	if got, _ := bus.RoleHolderFor("assistant"); got != holder {
		t.Fatalf("named session changed identity to %q", got)
	}
	if err := harness.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = harness.Wait()
	if out, _ := run("chain", "--from", "steward"); !strings.Contains(out, "assistant: "+stored+" (") || strings.Contains(out, "interactive session") {
		t.Fatalf("seat not returned after the harness ended: %s", out)
	}
}

func TestAssistantOwnerConfirmation(t *testing.T) {
	for _, answer := range []string{"yes", "no", "expired", "missing", "changed", "instruction", "oneshot"} {
		t.Run(answer, func(t *testing.T) {
			_, store := takeoverSandbox(t, "fake-steward")
			inst, err := store.Open(fleet.Family{Name: "fixture", Display: "Fixture", Policy: fleet.PolicySingle, Bindings: []string{"claude:opus5.5"}}, fleet.OpenOptions{})
			if err != nil {
				t.Fatal(err)
			}
			token := bus.HashSessionClaim(inst.UUID)
			if _, err := principal.ClaimInstanceIn(store, inst, principal.InstanceClaim{Session: token, OwnerPID: os.Getpid(), Mode: "interactive"}, true); err != nil {
				t.Fatal(err)
			}
			t.Setenv("BASHY_PRINCIPAL", principal.InstanceURN(inst.UUID))
			t.Setenv("BASHY_INSTANCE", inst.UUID)
			t.Setenv("BASHY_AGENT", "")
			t.Setenv("BASHY_SESSION_CLAIM", token)
			if answer == "oneshot" {
				if err := room.Join(room.Card{ID: "task", Mode: "oneshot", PID: os.Getpid(), HarnessPID: os.Getpid()}); err != nil {
					t.Fatal(err)
				}
			}
			old := team.ConfirmAssistant
			t.Cleanup(func() { team.ConfirmAssistant = old })
			asked := false
			team.ConfirmAssistant = func(ctx context.Context, key, title string, shown func(string)) (string, error) {
				asked = true
				if !strings.Contains(title, inst.UUID) || strings.Contains(key, token) {
					t.Fatal(title)
				}
				shown("fixture")
				switch answer {
				case "no", "expired":
					return "", errors.New(answer)
				case "missing":
					return "", nil
				case "changed":
					t.Setenv("BASHY_SESSION_CLAIM", "changed")
				}
				return "approved", nil
			}
			before, _ := team.CurrentAssistant()
			cmd := team.NewTeamCmd()
			args := []string{"take", "assistant", "--ask"}
			if answer == "instruction" {
				args = append(args, "--on-instruction", "yes")
			}
			cmd.SetArgs(args)
			err = cmd.Execute()
			after, _ := team.CurrentAssistant()
			if answer == "yes" {
				if err != nil || after != "instance/"+inst.UUID {
					t.Fatal(after, err)
				}
			} else if err == nil || after != before {
				t.Fatal(after, err)
			}
			if asked != (answer != "instruction" && answer != "oneshot") {
				t.Fatal("asked", asked, err)
			}
		})
	}
}
