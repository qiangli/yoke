package principal

import "testing"

// A-42: the one printer renders every case in the same form.
func TestIdentityStringOneForm(t *testing.T) {
	cases := []struct {
		name string
		id   Identity
		want string
	}{
		{
			"attended session shows agent and owner",
			Identity{Tool: "agy", Model: "helium", ModelSource: ModelObserved, Session: "agy-12345678",
				StartedBy: []Starter{{Kind: "owner", Name: "PERSON"}}},
			"agy:helium (session agy-12345678), started by owner:PERSON",
		},
		{
			"a manager's worker shows agent and manager",
			Identity{Tool: "codex", Model: "gpt6.3-astra", ModelSource: ModelObserved, Session: "weave-9",
				StartedBy: []Starter{{Kind: "manager", Name: "MANAGER", Context: "sprint 963"}, {Kind: "owner", Name: "PERSON"}}},
			"codex:gpt6.3-astra (session weave-9), started by manager:MANAGER (sprint 963) → owner:PERSON",
		},
		{
			"a worker's worker keeps the whole chain",
			Identity{Tool: "muse", Model: "muse-spark1.3", ModelSource: ModelDeclared, Session: "weave-10",
				StartedBy: []Starter{{Kind: "worker", Name: "W1"}, {Kind: "manager", Name: "MANAGER"}, {Kind: "owner", Name: "PERSON"}}},
			"muse:muse-spark1.3 (session weave-10), started by worker:W1 → manager:MANAGER → owner:PERSON",
		},
		{
			"an ordinary shell shows the person and no agent",
			Identity{StartedBy: []Starter{{Kind: "owner", Name: "PERSON"}}},
			"owner:PERSON",
		},
		{
			"an unseen model says unknown, never a guess",
			Identity{Tool: "agy", ModelSource: ModelUnknown, Session: "agy-12345678",
				StartedBy: []Starter{{Kind: "owner", Name: "PERSON"}}},
			"agy:unknown (session agy-12345678), started by owner:PERSON",
		},
		{
			"nothing known prints nothing (old records unchanged)",
			Identity{},
			"",
		},
	}
	for _, tc := range cases {
		if got := tc.id.String(); got != tc.want {
			t.Errorf("%s: String() = %q, want %q", tc.name, got, tc.want)
		}
	}
}
