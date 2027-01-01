package agentlaunch

import (
	"slices"
	"testing"
)

// TestStartedSessionNameAtEveryStart: the one function every start uses takes
// out each variable a starter is named by, names the session of an agent
// starter until the start gives a name, and adds nothing for a person.
func TestStartedSessionNameAtEveryStart(t *testing.T) {
	const unnamed = "unnamed-agent"
	urn := func(n string) string { return "BASHY_PRINCIPAL=dhnt:agent/" + n }
	for _, name := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "WEAVE_CONDUCTOR", InstanceEnv, InstanceUUIDEnv} {
		got := WithoutStarterName([]string{"KEEP=1", name + "=starter"})
		if want := []string{"KEEP=1", "BASHY_AGENT=" + unnamed, "BASHY_AGENT_ID=" + unnamed, urn(unnamed)}; !slices.Equal(got, want) {
			t.Errorf("starter named by %s: %v, want %v", name, got, want)
		}
	}
	if got, want := WithoutStarterName([]string{urn("starter")}), []string{"BASHY_AGENT=" + unnamed, "BASHY_AGENT_ID=" + unnamed, urn(unnamed)}; !slices.Equal(got, want) {
		t.Errorf("starter named by its principal: %v, want %v", got, want)
	}
	person := []string{"KEEP=1", "BASHY_PRINCIPAL=dhnt:person/kim", "BASHY_AGENT="}
	if got, want := WithoutStarterName(person), person[:2]; !slices.Equal(got, want) {
		t.Errorf("person starter: %v, want %v", got, want)
	}
	started := WithoutStarterName([]string{"BASHY_AGENT=starter", "WEAVE_CONDUCTOR=starter"})
	if got, want := WithOwnName(started, "worker"), []string{"BASHY_AGENT_ID=worker", urn("worker"), "BASHY_AGENT=worker"}; !slices.Equal(got, want) {
		t.Errorf("own name after an agent starter: %v, want %v", got, want)
	}
	if got := WithOwnName(started, " "); !slices.Equal(got, started) {
		t.Errorf("no own name: %v, want unchanged %v", got, started)
	}
	if got, want := WithOwnName(WithoutStarterName(person), "worker"), []string{"KEEP=1", "BASHY_PRINCIPAL=dhnt:person/kim", "BASHY_AGENT=worker"}; !slices.Equal(got, want) {
		t.Errorf("own name after a person starter: %v, want %v", got, want)
	}
	named := PrincipalEnv(started, Launch{Nick: "worker", ToolName: "claude", Tool: "claude"})
	for _, kv := range named {
		if unnamedEntry(kv) {
			t.Errorf("a named start kept %s", kv)
		}
	}
	if !slices.Contains(named, urn("worker")) || !slices.Contains(named, "BASHY_AGENT_ID=worker") {
		t.Errorf("a named start did not name the session: %v", named)
	}
}
