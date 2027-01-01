package weave

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/steward"
)

// Use the real team store and bus role resolver, with a separate profile,
// room, catalog, board and steward directory for every fixture.
func deliveryProfile(t *testing.T, user, vendor string) *sprintLinkStoryFixture {
	t.Helper()
	f := newSprintLinkStoryFixture(t, false)
	t.Setenv("USER", user)
	t.Setenv("LOGNAME", user)
	t.Setenv("BASHY_STEWARD_DIR", filepath.Join(f.home, "isolated-steward"))
	cat := fleetCatalog()
	for _, a := range []fleet.Agent{
		{Name: "guide", Aliases: []string{"guide-alt"}, Tool: vendor, Model: "medium"},
		{Name: "delegate", Aliases: []string{"delegate-alt"}, Tool: vendor, Model: "medium"},
		{Name: "direct", Aliases: []string{"assistant", "steward"}, Tool: "local", Model: "small"},
	} {
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func profileRoster(t *testing.T, owner, assistant string) string {
	t.Helper()
	dir := filepath.Join(os.Getenv("BASHY_HOME"), "team")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "roles.json")
	data, err := json.Marshal(map[string]any{"owner": owner, "assistant": assistant, "roles": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDeliveryProfileRoleResolution(t *testing.T) {
	for _, p := range []struct{ user, vendor string }{{"first", "provider-one"}, {"second", "provider-two"}} {
		t.Run(p.user, func(t *testing.T) {
			f := deliveryProfile(t, p.user, p.vendor)
			check := func(want string, names ...string) {
				t.Helper()
				for _, name := range names {
					role, holder := deliverySeat(name)
					if role != want || want != "" && holder != "guide" {
						t.Errorf("address %q maps to %q holder %q, expected %q", name, role, holder, want)
					}
				}
			}
			for _, state := range []string{"no team", "vacant roles"} {
				if state == "vacant roles" {
					profileRoster(t, p.user, "")
				}
				check("", "guide", "delegate", "direct", "assistant", "@member:steward")
				for _, addr := range []string{"role:assistant", "role:steward", "team.assistant"} {
					if err := checkDeliveryMandate(1, f.story.ID, addr, "claim"); err == nil {
						t.Errorf("%s: vacant role %s accepted", state, addr)
					}
				}
			}
			profileRoster(t, p.user, "guide")
			for _, c := range []room.Card{
				{ID: "guide-window", Member: "guide", Mode: "interactive", PID: os.Getpid(), Binding: p.vendor + ":medium"},
				{ID: "child-window", Member: "delegate", Mode: "oneshot", PID: os.Getpid(), Binding: p.vendor + ":medium", LaunchedBy: "guide-window", Principal: "dhnt:agent/guide"},
			} {
				if err := room.Join(c); err != nil {
					t.Fatal(err)
				}
			}
			check("assistant", "guide", "guide-window", "@member:guide", "guide-alt", "role:assistant", "team.assistant", p.vendor+":medium", "dhnt:agent/guide")
			check("", "delegate", "delegate-alt", "child-window", "direct")
			if err := checkDeliveryMandate(1, f.story.ID, "delegate", "dispatch"); err != nil {
				t.Fatal(err)
			}
			profileRoster(t, p.user, "delegate")
			check("", "guide", "guide-window", "guide-alt")
			if role, holder := deliverySeat("child-window"); role != "assistant" || holder != "delegate" {
				t.Fatal(role, holder)
			}
		})
	}
}

func TestDeliveryProfileOrderScope(t *testing.T) {
	f := deliveryProfile(t, "first", "provider-one")
	// Persist the fixture's legacy UUID before changing any environment
	// labels. The identity of the underlying sprint must stay constant.
	q, err := loadWeaveQueue(f.board)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveWeaveQueue(f.board, q); err != nil {
		t.Fatal(err)
	}
	previous := deliveryCaller
	t.Cleanup(func() { deliveryCaller = previous })
	deliveryCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Person: true}, nil }
	previousScope := deliveryScope
	t.Cleanup(func() { deliveryScope = previousScope })
	local := steward.Scope{Machine: "machine-a", Account: "account-a", Host: "display"}
	deliveryScope = steward.StaticScope(local)
	source := os.Getenv("BASHY_HOME")
	path := profileRoster(t, "first", "guide")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	m := deliveryMandate{Sprint: 1, Story: f.story.ID, Role: "assistant", Action: "claim"}
	issue := func() {
		t.Helper()
		if _, out, err := f.run(t, "personal", "1", f.story.ID, "--role", "assistant", "--action", "claim", "--scope", "repair a parser"); err != nil {
			t.Fatal(out, err)
		}
	}
	claim := func(target string) error { return checkDeliveryMandate(1, f.story.ID, target, "claim") }
	issue()
	// Copy the order and roster with their original timestamps, as in a
	// synced profile, and keep the same shared sprint and story.
	order, err := os.ReadFile(m.file())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_HOME", t.TempDir())
	clone := profileRoster(t, "first", "guide")
	if err := os.Chtimes(clone, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(m.file()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.file(), order, 0600); err != nil {
		t.Fatal(err)
	}
	if claim("guide") == nil {
		t.Error("copied profile inherited an order")
	}
	t.Setenv("BASHY_HOME", source)
	for _, foreign := range []steward.Scope{{Machine: "machine-a", Account: "account-b", Host: "display"}, {Machine: "machine-b", Account: "account-a", Host: "display"}} {
		deliveryScope = steward.StaticScope(foreign)
		if claim("guide") == nil {
			t.Fatal("shared profile order crossed OS scope", foreign)
		}
	}
	local.Host = "renamed"
	deliveryScope = steward.StaticScope(local)
	t.Setenv("USER", "renamed")
	if err := claim("guide"); err != nil {
		t.Fatal("same profile must retain its decision", err)
	}
	issue()
	profileRoster(t, "first", "delegate")
	if claim("delegate") == nil {
		t.Fatal("successor inherited the order")
	}
	profileRoster(t, "first", "guide")
	if err := os.Chtimes(path, info.ModTime().Add(time.Second), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if claim("guide") == nil {
		t.Fatal("returning holder reused the order")
	}
}

type deliveryFixtureVerifier struct{}

func (deliveryFixtureVerifier) Name() string { return "delivery-fixture" }
func (v deliveryFixtureVerifier) VerifyCapability(context.Context, steward.Capability) (steward.Attestation, error) {
	return steward.Attestation{Verifier: v.Name(), Channel: "test", Grade: steward.GradeVerified, Approved: true, At: time.Now().UTC()}, nil
}

func TestDeliveryProfileStewardSession(t *testing.T) {
	deliveryProfile(t, "third", "provider-three")
	dir := os.Getenv("BASHY_STEWARD_DIR")
	st, err := steward.Open(dir, steward.WithRegistryRoot(t.TempDir()), steward.WithVerifier(deliveryFixtureVerifier{}))
	if err != nil {
		t.Fatal(err)
	}
	holder := principal.Ref{Kind: principal.KindAgent, Name: "guide-window"}
	now := time.Now().UTC()
	grant, err := st.Authorize(t.Context(), steward.GrantRequest{Action: steward.ActionClaim, Grantee: holder, Actor: "third", Reason: "isolated fixture", Attended: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	view, err := st.Claim(t.Context(), holder, steward.SeatRequest{Intent: "fixture", GrantID: grant.ID, Attended: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	session, err := json.Marshal(map[string]any{"agent": "guide", "supervisor_pid": os.Getpid(), "epoch": view.Authority.Epoch, "seat_held": true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session.json"), session, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"steward", "guide", "guide-alt", "provider-three:medium"} {
		if role, who := deliverySeat(name); role != "steward" || who != "guide" {
			t.Errorf("%s got %s %s", name, role, who)
		}
	}
	if err := st.Release(holder, view.Authority.Epoch, "test complete", time.Now()); err != nil {
		t.Fatal(err)
	}
	if role, _ := deliverySeat("guide"); role != "" {
		t.Fatalf("retired steward still counts as %s", role)
	}
}
