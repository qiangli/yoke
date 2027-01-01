package book

import (
	"context"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
)

// noAgentSignals clears every variable that marks the caller as an agent and
// sets the harness detector, so the test says alone who is calling.
func noAgentSignals(t *testing.T, harness string) {
	t.Helper()
	for _, key := range append(fleet.MarkerEnvs(),
		"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_PRINCIPAL", "BASHY_INSTANCE", "BASHY_INSTANCE_UUID") {
		t.Setenv(key, "")
	}
	old := principal.DetectAgentTool
	t.Cleanup(func() { principal.DetectAgentTool = old })
	principal.DetectAgentTool = func() (string, bool) { return harness, harness != "" }
}

// The contact scope limits an agent whichever signal says it is one. Before,
// only BASHY_AGENT counted: a session known as an agent by its harness alone
// was read as the owner, and no rule applied to it.
func TestScopeAgentIsNamedByAnyAgentSignal(t *testing.T) {
	const instance = "0190f3a2-7c1e-7a4b-9d53-2f6e8b1c4a70"
	for _, tc := range []struct {
		name, harness string
		env           map[string]string
		want          string
	}{
		{name: "the person at their own terminal", want: ""},
		{name: "the name variable", env: map[string]string{"BASHY_AGENT": "reviewer"}, want: "reviewer"},
		{name: "the name variable before a harness", harness: "codex", env: map[string]string{"BASHY_AGENT": "reviewer"}, want: "reviewer"},
		{name: "a harness alone", harness: "codex", want: "codex"},
		{name: "another name variable alone", env: map[string]string{"WEAVE_AGENT": "worker"}, want: "worker"},
		{name: "an agent principal alone", env: map[string]string{"BASHY_PRINCIPAL": "dhnt:agent/reviewer"}, want: "reviewer"},
		{name: "a person principal", env: map[string]string{"BASHY_PRINCIPAL": "dhnt:person/kim"}, want: ""},
		{name: "an instance alone", env: map[string]string{"BASHY_INSTANCE": instance}, want: instance},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noAgentSignals(t, tc.harness)
			t.Setenv("BASHY_HOME", t.TempDir())
			t.Setenv("BASHY_ROOM_DIR", t.TempDir())
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			got := Agent(context.Background())
			if got != tc.want {
				t.Fatalf("Agent() = %q, want %q", got, tc.want)
			}
			err := Authorize(got, Reach, Target{ID: "kim"}, "test")
			if tc.want == "" && err != nil {
				t.Fatalf("the person is refused: %v", err)
			}
			if tc.want != "" && err == nil {
				t.Fatalf("agent %q reaches a contact that no rule opens to it", got)
			}
		})
	}
}

func TestScopeAgentOfTheGatewayIsNotTheCaller(t *testing.T) {
	noAgentSignals(t, "codex")
	if got := Agent(WithGatewayAgent(context.Background())); got != GatewayAgent {
		t.Fatalf("Agent() = %q, want %q", got, GatewayAgent)
	}
}
