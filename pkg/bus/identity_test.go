package bus

import (
	"os/user"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
)

func ancestorOnly(pid int) func(int) bool {
	return func(p int) bool { return p == pid }
}

// A-43 (derivation half): the identity comes from the launch records —
// an attended session, a manager's worker, and a worker's worker.
func TestIdentityFromLaunchRecords(t *testing.T) {
	login := "PERSON"
	cards := []room.Card{
		{ID: "weave-9", Member: "codex-gpt6.3-astra", Tool: "codex", Model: "gpt6.3-astra",
			Principal: "manager-agent", Mode: "weave", Task: "sprint 963", PID: 42},
		{ID: "claude-mgr", Member: "manager-agent", Tool: "claude", Model: "opus5.5",
			Principal: "PERSON", Role: "conductor", PID: 43},
		{ID: "weave-10", Member: "worker-two", Tool: "muse", Model: "muse-spark1.3",
			Principal: "codex-gpt6.3-astra", Mode: "weave", PID: 44},
	}
	id, ok := identityFor(ProcessSpeaker{Name: "codex-gpt6.3-astra"}, true, cards, ancestorOnly(42), login)
	if !ok || id.String() != "codex:gpt6.3-astra (session weave-9), started by manager:manager-agent (sprint 963) → owner:PERSON" {
		t.Fatalf("worker identity = %q (ok=%v)", id.String(), ok)
	}
	id, ok = identityFor(ProcessSpeaker{Name: "worker-two"}, true, cards, ancestorOnly(44), login)
	if !ok || !strings.Contains(id.String(), "started by worker:codex-gpt6.3-astra → manager:manager-agent") {
		t.Fatalf("chained identity = %q (ok=%v)", id.String(), ok)
	}
	// Attended: the person speaks through the tool; the card refines it.
	attended := []room.Card{{ID: "agy-12345678", Tool: "agy", PID: 42}}
	id, ok = identityFor(ProcessSpeaker{Name: login, Channel: "agy"}, true, attended, ancestorOnly(42), login)
	if !ok || id.String() != "agy:unknown (session agy-12345678), started by owner:PERSON" {
		t.Fatalf("attended identity = %q (ok=%v)", id.String(), ok)
	}
	// Ordinary shell: the person, and no agent.
	id, ok = identityFor(ProcessSpeaker{}, false, nil, ancestorOnly(-1), login)
	if !ok || id.Agent() != "" || id.String() != "owner:PERSON" {
		t.Fatalf("shell identity = %q (ok=%v)", id.String(), ok)
	}
}

// A-43 (record half): a board post saves the identity at send time.
func TestPostStampsAgentIdentity(t *testing.T) {
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	speaker := ProcessSpeaker{Name: owner.Username, Channel: "agy"}
	frontDoorSpeaker.Store(&speaker)
	t.Cleanup(func() { frontDoorSpeaker.Store(nil) })

	if _, err := sendResolved(SendRequest{From: owner.Username, Body: "identity stamp probe"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	posts, err := Posts()
	if err != nil || len(posts) == 0 {
		t.Fatalf("posts = %v, %v", posts, err)
	}
	p := posts[len(posts)-1]
	if p.Identity == nil {
		t.Fatal("post carries no identity")
	}
	if p.Identity.Agent() != "agy:unknown" || p.Identity.ModelSource != principal.ModelUnknown {
		t.Fatalf("post identity agent = %q source = %q", p.Identity.Agent(), p.Identity.ModelSource)
	}
	if len(p.Identity.StartedBy) != 1 || p.Identity.StartedBy[0] != (principal.Starter{Kind: "owner", Name: owner.Username}) {
		t.Fatalf("post identity starter = %+v", p.Identity.StartedBy)
	}
	if got := formatPostIdentity(p); !strings.Contains(got, "agy:unknown") || !strings.Contains(got, "started by owner:"+owner.Username) {
		t.Fatalf("rendered identity = %q", got)
	}
	// From remains the speaker; the identity is only attribution.
	if p.From != owner.Username {
		t.Fatalf("post From = %q, want the speaker %q", p.From, owner.Username)
	}
}

// A-44: a false environment name changes nothing, an unseen model says
// unknown, and an old post still prints.
func TestIdentityNeverFromEnvironment(t *testing.T) {
	t.Setenv("BASHY_AGENT", "evil-agent")
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/evil-agent")
	t.Setenv("WEAVE_AGENT", "evil-agent")
	cards := []room.Card{{ID: "agy-12345678", Tool: "agy", PID: 42}}
	id, ok := identityFor(ProcessSpeaker{Name: "PERSON", Channel: "agy"}, true, cards, ancestorOnly(42), "PERSON")
	if !ok || strings.Contains(id.String(), "evil") {
		t.Fatalf("identity took an environment name: %q", id.String())
	}
	if id.ModelSource != principal.ModelUnknown || id.Agent() != "agy:unknown" {
		t.Fatalf("unseen model = %q (%q), want agy:unknown", id.Agent(), id.ModelSource)
	}
	// A model stated only by the catalog binding is shown as declared.
	declared := []room.Card{{ID: "weave-1", Member: "custom-agent", Tool: "agy", Principal: "PERSON", PID: 42}}
	old := FleetAgentLookup
	FleetAgentLookup = func(name string) (fleet.Agent, bool) {
		return fleet.Agent{Tool: "agy", Model: "helium-next"}, name == "custom-agent"
	}
	t.Cleanup(func() { FleetAgentLookup = old })
	id, ok = identityFor(ProcessSpeaker{Name: "custom-agent"}, true, declared, ancestorOnly(42), "PERSON")
	if !ok || id.Agent() != "agy:helium-next" || id.ModelSource != principal.ModelDeclared {
		t.Fatalf("declared identity = %q (%q)", id.Agent(), id.ModelSource)
	}
	// Old records without the fields print exactly as before.
	legacy := Post{From: "PERSON", Body: "old post"}
	if got := formatPostIdentity(legacy); got != "" {
		t.Fatalf("legacy post identity render = %q, want empty", got)
	}
}
