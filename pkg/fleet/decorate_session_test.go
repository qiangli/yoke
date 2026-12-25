package fleet

import "testing"

// A member keeps its drawn name while a session of the same binding, or a
// temporary clone, is in the catalog.
func TestNicknameStableWhileSessionsRun(t *testing.T) {
	nick := func(agents ...Agent) string {
		decorateAgents(agents, nil)
		for _, a := range agents {
			if a.Name == "zcode-glm-5.3" {
				return a.NickName()
			}
		}
		return ""
	}
	member := Agent{Name: "zcode-glm-5.3", Tool: "zcode", Model: "glm-5.3"}
	want := nick(member)
	if want == "" {
		t.Fatal("no name drawn")
	}
	for _, passing := range []Agent{
		{Name: "pool-abc", Tool: "zcode", Model: "glm-5.3"},
		{Name: "a-clone", Tool: "zcode", Model: "glm-5.3", ClonedFrom: "zcode-glm-5.3"},
		{Name: "a-trial", Tool: "zcode", Model: "glm-5.3", Ephemeral: true},
	} {
		if got := nick(passing, member); got != want {
			t.Errorf("with %s the member is called %q, not %q", passing.Name, got, want)
		}
	}
}
