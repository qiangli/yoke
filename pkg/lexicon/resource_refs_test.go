package lexicon_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/lexicon"
	"github.com/qiangli/yoke/pkg/ref"
)

func TestDefineResourceRecords(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASHY_HOME", root)
	t.Setenv("BASHY_RESOURCES_PATH", "")
	t.Setenv("BASHY_RESOURCEKINDS_PATH", "")
	opts := []fleet.Option{fleet.WithRoot(root), fleet.WithoutCloudOverlay()}
	c := fleet.New(opts...)
	if err := c.SaveResourceKind(fleet.ResourceKind{Name: "dataset", Match: "member"}); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveResource(fleet.Resource{Name: "reports", Aliases: []string{"results"}, Kind: "dataset", Members: []string{"r1"}}); err != nil {
		t.Fatal(err)
	}
	old := lexicon.RefResolvers
	t.Cleanup(func() { lexicon.RefResolvers = old })
	lexicon.RefResolvers = ref.NewRegistry()
	fleet.RegisterRefs(lexicon.RefResolvers, opts...)
	for input, want := range map[string]string{"resource:results": "resource:reports", "urn:dhnt:resourcekind:dataset": "resourcekind:dataset"} {
		var out bytes.Buffer
		cmd := lexicon.NewDefineCmd()
		cmd.SetArgs([]string{input, "--json"})
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%s: %v %s", input, err, out.String())
		}
		var n ref.Node
		if err := json.Unmarshal(out.Bytes(), &n); err != nil || n.Ref != want {
			t.Fatalf("%s: %v %s", input, err, out.String())
		}
	}
}
