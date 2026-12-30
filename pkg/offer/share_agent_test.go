package offer

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/broker"
	"github.com/qiangli/yoke/pkg/cligw"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
)

// shareAgentFixture adds an agent tool, a plain program and the owner's own
// commands around them.
func shareAgentFixture(t *testing.T) *[]string {
	t.Helper()
	calls := offerFixture(t)
	cat := fleet.New()
	args := &fleet.CommandSchema{Flags: []fleet.CommandFlag{{Name: "text"}}}
	thinker := fleet.Tool{Name: "thinker", Kind: fleet.ToolKindCLI, Commands: []fleet.ToolCommand{
		{Name: "ponder", Mode: "print", Slash: "/ponder {args}", Args: args},
		{Name: "count", Mode: "print", Slash: "count {args}", Exec: "thinker count {args}", Args: args},
		{Name: "ask-web", Mode: "http", Effects: []string{"read"}, HTTP: &fleet.ToolCommandHTTPAction{Method: "POST", URL: "http://127.0.0.1:1/x", TokenFile: "token", Args: []fleet.ToolCommandHTTPArg{{Name: "text"}}}},
	}}
	thinker.CLI.Binary = "thinker"
	thinker.CLI.Launch.Exec = "thinker -p {prompt}"
	thinker.CLI.Launch.SteerExec = "thinker"
	for _, err := range []error{
		cat.SaveTool(thinker),
		cat.SaveModel(fleet.Model{Name: "thought", Kind: fleet.ModelKindSubscription}),
		cat.SaveModel(fleet.Model{Name: "engine-model", Kind: fleet.ModelKindLocal}),
		cat.SaveModel(fleet.Model{Name: "plain-answers", Kind: fleet.ModelKindSubscription}),
		cat.SaveAgent(fleet.Agent{Name: "plain-one", Tool: "claude", Model: "plain-answers"}),
		cat.SaveAgent(fleet.Agent{Name: "thinker-one", Tool: "thinker", Model: "thought"}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]fleet.Command{
		"by-path":    {Exec: []string{"/opt/x/thinker", "-p"}},
		"by-env":     {Exec: []string{"env", "A=1", "thinker"}},
		"by-exe":     {Exec: []string{`C:\x\Thinker.exe`, "-p"}},
		"by-bashy":   {Exec: []string{"bashy", "chat"}},
		"by-script":  {Script: "cat | thinker -p \"$1\""},
		"plain-text": {Script: "wc -w"},
	} {
		c.Name, c.Synopsis, c.Effects, c.Args = name, "fixture", []string{"read"}, args
		if err := cat.SaveCommand(c); err != nil {
			t.Fatal(name, err)
		}
	}
	return calls
}

var shareAgentCases = map[string]bool{
	"thinker-one": true, "thinker:ponder": true, "thinker:count": true,
	"by-path": true, "by-env": true, "by-exe": true, "by-bashy": true, "by-script": true,
	"thought":         true, // served only by a tool that keeps its own tools
	"thinker:ask-web": false, "engine-model": false, "plain-answers": false, "plain-text": false, "fixture-counter": false,
}

// Other people start an agent of this computer only after the owner's yes to
// that one offer. What runs decides, not the class name.
func TestShareAgentAtTheOffer(t *testing.T) {
	calls := shareAgentFixture(t)
	cat := fleet.New()
	for name, starts := range shareAgentCases {
		d, err := Offerable(cat, name)
		if err != nil {
			t.Fatal(name, err)
		}
		if got := startsAgent(cat, d); got != starts {
			t.Errorf("%s: starts an agent = %v, want %v", name, got, starts)
		}
	}
	thinker, _ := cat.Tool("thinker")
	for _, c := range []fleet.ToolCommand{{Name: "steer", Mode: "tui"}, {Name: "new", Mode: "unknown"}} {
		if !cat.RunsAgent(thinker, c) {
			t.Errorf("mode %s of an agent tool needs no switch", c.Mode)
		}
	}
	*calls = nil
	words := []string{"by-script", "--email", "a@example.test", "--circle", "my team", "--limit", "3"}
	_, err := runMount(t, NewOfferCmd(), words...)
	if err == nil || !strings.Contains(err.Error(), "bashy offer by-script --circle='my team' --email=a@example.test --limit=3 --share-agent") || !strings.Contains(err.Error(), "can read your files") {
		t.Fatalf("refusal: %v", err)
	}
	if len(*calls) != 0 {
		t.Fatalf("an app was made before the refusal: %q", *calls)
	}
	if out, err := runMount(t, NewOfferCmd(), append(words, "--share-agent")...); err != nil || !strings.Contains(out, "Switch it off with: bashy offer by-script --share-agent=false") {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := runMount(t, NewOfferCmd(), "plain-text", "--group", "g"); err != nil || !strings.Contains(out, "bashy cannot see that") {
		t.Fatalf("%v %s", err, out)
	}
	// The owner's own computers need no switch.
	if out, err := runMount(t, NewOfferCmd(), "by-path", "--owner"); err != nil || strings.Contains(out, "warning") {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := runMount(t, NewOfferCmd(), "nothing-here", "--share-agent"); err == nil || !strings.Contains(err.Error(), "no offer nothing-here yet") {
		t.Fatalf("%v", err)
	}
}

// Every call asks again: offers from before the switch, and commands changed
// after the offer.
func TestShareAgentAtEveryCall(t *testing.T) {
	shareAgentFixture(t)
	cat := fleet.New()
	dir, err := broker.OffersDir()
	if err != nil {
		t.Fatal(err)
	}
	old := func(name string) {
		t.Helper()
		d, err := Offerable(cat, name)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(d)
		if err := broker.SaveOffer(dir, broker.OfferRecord{Name: name, Definition: raw, Digest: "d", SSOSecret: "s"}); err != nil {
			t.Fatal(err)
		}
	}
	// An ended context: an admitted call stops before any launch.
	call := func(rec broker.OfferRecord, principal, relation string) string {
		ctx, cancel := context.WithCancel(cligw.WithPrincipal(coopauth.WithOfferCaller(t.Context(), coopauth.OfferCaller{Relation: relation, User: "u"}), principal))
		cancel()
		_, _, err := runOffer(ctx, rec, map[string]any{})
		if err == nil {
			return ""
		}
		return err.Error()
	}
	const refused = "allows it with: bashy offer "
	for name, starts := range shareAgentCases {
		d, err := Offerable(cat, name)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(d)
		rec := broker.OfferRecord{Name: name, Definition: raw, TokenCap: 40}
		for _, c := range []struct{ principal, relation string }{{"member:u", coopauth.RelMember}, {"peer:bob", ""}, {"", ""}} {
			if got := strings.Contains(call(rec, c.principal, c.relation), refused+name+" --share-agent"); got != starts {
				t.Errorf("%s from %q: refused = %v, want %v", name, c.principal, got, starts)
			}
		}
		for _, c := range []struct{ principal, relation string }{{"owner", ""}, {"member:u", coopauth.RelOwner}} {
			if msg := call(rec, c.principal, c.relation); strings.Contains(msg, refused) {
				t.Errorf("%s: the owner was refused: %s", name, msg)
			}
		}
		rec.ShareAgent = true
		if msg := call(rec, "member:u", coopauth.RelMember); strings.Contains(msg, refused) {
			t.Errorf("%s: refused after the owner's yes: %s", name, msg)
		}
	}

	// The command in the refusal repairs an earlier offer, and =false stops it.
	old("by-script")
	list := func() string {
		out, err := runMount(t, NewOfferCmd(), "list")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := list(); !strings.Contains(out, "stopped: ") {
		t.Fatalf("list: %s", out)
	}
	for _, on := range []string{"--share-agent", "--share-agent=false"} {
		if out, err := runMount(t, NewOfferCmd(), "by-script", on); err != nil {
			t.Fatal(out, err)
		}
		rec, err := broker.LoadOffer(dir, "by-script")
		if err != nil {
			t.Fatal(err)
		}
		want := on != "--share-agent"
		if got := strings.Contains(call(rec, "member:u", coopauth.RelMember), refused); got != want || strings.Contains(list(), "stopped: ") != want || rec.SSOSecret != "s" {
			t.Fatalf("%s: refused = %v, record %+v", on, got, rec)
		}
	}

	// A harmless command that is changed later is stopped at the next call.
	d, _ := Offerable(cat, "plain-text")
	raw, _ := json.Marshal(d)
	c, _ := cat.Command("plain-text")
	c.Script = "thinker"
	if err := cat.SaveCommand(c); err != nil {
		t.Fatal(err)
	}
	if msg := call(broker.OfferRecord{Name: "plain-text", Definition: raw}, "member:u", coopauth.RelMember); !strings.Contains(msg, refused) {
		t.Fatalf("changed command: %s", msg)
	}
}
