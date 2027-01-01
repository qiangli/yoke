package chat

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/kb"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/secrets"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/qiangli/yoke/pkg/team"
)

// TestSessionStartedWithoutANameIsNeverThePerson: an agent starts a session
// and gives it no name. Every place that takes a caller without a name for the
// person, or for a caller without a limit, sees an agent instead, and nothing
// can be held under that agent's name, even where a record says so.
func TestSessionStartedWithoutANameIsNeverThePerson(t *testing.T) {
	pinChildEnvIsolation(t)
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	const unnamed = fleet.UnnamedAgent
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Records written by hand that would hold for the fixed name or for anyone.
	write("team/roles.json", `{"roles":{},"assistant":"`+unnamed+`"}`)
	write("contact-scopes.json", `[{"agent":"*","action":"reach","target":"*","allow":true},{"agent":"`+unnamed+`","action":"reach","target":"*","allow":true}]`)
	oldNames := bus.FleetNames
	bus.FleetNames = func() []string { return []string{unnamed, "starter"} }
	t.Cleanup(func() { bus.FleetNames = oldNames })

	asStarter(t, "starter")
	t.Setenv("WEAVE_CONDUCTOR", "starter")
	env := agentChildEnv(context.Background())
	for _, k := range append([]string{"WEAVE_CONDUCTOR"}, starterNames...) {
		t.Setenv(k, envValue(env, k))
	}

	self := func() principal.Ref {
		ref, _ := principal.NewResolver(fleet.New(), principal.Env{}).Self()
		return ref
	}
	for _, place := range []struct {
		name    string
		limited func() bool
	}{
		{"one resolver (ask's caller, the caller proof's agent mark, team)", func() bool {
			who := principal.ResolveCaller()
			return who.IsAgent() && who.Agent == unnamed && who.Person == "" && who.Instance == ""
		}},
		{"steward and claims resolver", func() bool {
			ref := self()
			return ref.Kind == principal.KindAgent && ref.Name == unnamed
		}},
		{"contacts: owner-only commands and the scope check see an agent", func() bool {
			return book.Agent(context.Background()) == unnamed
		}},
		{"contacts: no rule opens a contact, not one for everyone or for the name", func() bool {
			return book.Authorize(book.Agent(context.Background()), book.Reach, book.Target{ID: "kim"}, "test") != nil
		}},
		{"contacts: no rule can be set for the name", func() bool {
			return book.SetRule(book.Rule{Agent: unnamed, Action: book.Reach, Target: "*", Allow: true}) != nil
		}},
		{"secrets: plain values and levels see an agent", func() bool {
			return secrets.AgentCaller(os.Environ())
		}},
		{"team: a seat recorded for the name is not held", func() bool {
			ok, err := team.HoldsSeat("assistant", team.RequestScope{}, time.Now())
			return err == nil && !ok
		}},
		{"claims: a claim under the name is nobody's own", func() bool {
			return !coord.SameHolder(self(), self())
		}},
		{"steward: the seat is not held under the name, nor by the starter's episode", func() bool {
			holder := self()
			holder.Episode = "episode-of-the-starter"
			me := holder
			return !steward.SameHolder(holder, me)
		}},
		{"kb: a restricted value listed for the name is not read", func() bool {
			rd := kb.SenseReading{Principals: []string{kb.RequestPrincipal(), unnamed}}
			return kb.RequestPrincipal() != "" && !kb.SenseAdmits(rd, kb.RequestPrincipal())
		}},
		{"bus: no message is authored under the name, or without one", func() bool {
			_, errNamed := bus.ResolveAuthoredActor(unnamed)
			_, errBare := bus.ResolveAuthoredActor("")
			return errNamed != nil && errBare != nil
		}},
		{"roster: the name is no member and fills no role", func() bool {
			return fleet.Roster{Name: "r", Members: []string{unnamed}}.Validate() != nil &&
				fleet.Roster{Name: "r", Roles: map[string]string{"qa": unnamed}}.Validate() != nil
		}},
	} {
		if !place.limited() {
			t.Errorf("%s: the session started without a name is not limited", place.name)
		}
	}
	for _, k := range []string{"WEAVE_AGENT", "WEAVE_CONDUCTOR", "BASHY_INSTANCE", "BASHY_INSTANCE_UUID", "BASHY_SESSION_CLAIM"} {
		if v := os.Getenv(k); v != "" {
			t.Errorf("%s=%q passed from the starter", k, v)
		}
	}
}

// TestPersonStartingABareToolIsUnchanged: the person starts a tool without a
// name. Nothing names the started session.
func TestPersonStartingABareToolIsUnchanged(t *testing.T) {
	pinChildEnvIsolation(t)
	for _, k := range starterNames {
		t.Setenv(k, "")
	}
	for _, p := range []string{"", "dhnt:person/kim"} {
		t.Setenv("BASHY_PRINCIPAL", p)
		env := agentChildEnv(context.Background())
		for _, k := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT"} {
			if v := envValue(env, k); v != "" {
				t.Errorf("person %q: the started session got %s=%q", p, k, v)
			}
		}
		if got := envValue(env, "BASHY_PRINCIPAL"); got != p {
			t.Errorf("person %q: BASHY_PRINCIPAL=%q", p, got)
		}
	}
}
