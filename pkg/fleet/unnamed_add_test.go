package fleet

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// TestAgentAddRefusesTheNameOfASessionStartedWithoutOne: the agent list does
// not take the one name that every session started without a name carries,
// as a name, a nickname or an alias, typed or imported. The refusal is the
// one the verbs give that take or read something under a name.
func TestAgentAddRefusesTheNameOfASessionStartedWithoutOne(t *testing.T) {
	opts := []Option{WithRoot(t.TempDir()), WithBaselineFS(fstest.MapFS{}), WithoutCloudOverlay()}
	c := New(opts...)
	if err := c.SaveTool(Tool{Name: "runner", Kind: ToolKindCLI}); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveModel(Model{Name: "seat"}); err != nil {
		t.Fatal(err)
	}
	want := UnnamedAgentRefusal("agent add").Error()
	refused := func(t *testing.T, err error) {
		t.Helper()
		if err == nil || err.Error() != want {
			t.Errorf("error = %v\nwant: %s", err, want)
		}
		agents, _ := New(opts...).Agents()
		for _, a := range agents {
			if IsUnnamedAgent(a.Name) || IsUnnamedAgent(a.Nick) || slices.ContainsFunc(a.Aliases, IsUnnamedAgent) {
				t.Errorf("the agent list took %+v", a)
			}
		}
	}
	for name, args := range map[string][]string{
		"name":          {"add", UnnamedAgent, "--tool", "runner", "--model", "seat"},
		"name, forced":  {"add", UnnamedAgent, "--tool", "runner", "--model", "seat", "--force"},
		"name, in caps": {"add", "Unnamed-Agent", "--tool", "runner", "--model", "seat"},
		"alias":         {"add", "worker", "--tool", "runner", "--model", "seat", "--alias", UnnamedAgent},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := runCmd(t, NewAgentsCmd(opts...), args...)
			refused(t, err)
		})
	}
	for name, doc := range map[string]string{
		"imported name":     "agents:\n - name: " + UnnamedAgent + "\n   tool: runner\n   model: seat\n",
		"imported nickname": "agents:\n - name: worker\n   nick: " + UnnamedAgent + "\n   tool: runner\n   model: seat\n",
	} {
		t.Run(name, func(t *testing.T) {
			cmd := NewAgentsCmd(opts...)
			cmd.SetIn(strings.NewReader(doc))
			_, err := runCmd(t, cmd, "add", "-")
			refused(t, err)
		})
	}
	if _, err := runCmd(t, NewAgentsCmd(opts...), "add", "worker", "--tool", "runner", "--model", "seat"); err != nil {
		t.Fatalf("a name of its own: %v", err)
	}
}
