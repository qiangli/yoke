package fleet

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/ref"
)

func TestResourceRefLifecycle(t *testing.T) {
	for _, env := range []string{"BASHY_RESOURCES_PATH", "BASHY_RESOURCEKINDS_PATH", "BASHY_RESOURCES_DIR", "BASHY_RESOURCEKINDS_DIR"} {
		t.Setenv(env, "")
	}
	root := t.TempDir()
	t.Setenv("BASHY_HOME", root)
	c := New(WithRoot(root), WithoutCloudOverlay())
	g := ref.NewRegistry()
	c.RegisterRefs(g)
	missing := func(term string) {
		t.Helper()
		if _, err := g.Resolve(term); !errors.Is(err, ref.ErrNotFound) {
			t.Fatalf("%s: want missing record, got %v", term, err)
		}
	}
	missing("resource:results")
	missing("resourcekind:dataset")
	if err := c.SaveResourceKind(ResourceKind{Name: "dataset", Match: "member", Probe: "uninstalled"}); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveResource(Resource{Name: "reports", Title: "Test reports", Kind: "dataset", Aliases: []string{"results"}, Members: []string{"reports1"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ term, canonical, title, open string }{
		{"resource:reports", "resource:reports", "Test reports", "bashy resource show reports"},
		{"urn:dhnt:resource:results", "resource:reports", "Test reports", "bashy resource show reports"},
		{"resourcekind:dataset", "resourcekind:dataset", "dataset", "bashy resource kind show dataset"},
		{"urn:dhnt:resourcekind:dataset", "resourcekind:dataset", "dataset", "bashy resource kind show dataset"},
	} {
		n, err := g.Resolve(tc.term)
		if err != nil || n.Ref != tc.canonical || n.Title != tc.title || n.Open != tc.open || n.Status != "local" || n.Where != "local" {
			t.Errorf("%s: %+v, %v", tc.term, n, err)
		}
	}
	if _, err := ref.Parse("urn:dhnt:dataset:reports"); !errors.Is(err, ref.ErrUnknownKind) {
		t.Fatalf("claim kind changed grammar: %v", err)
	}
	if err := c.RemoveResource("reports"); err != nil {
		t.Fatal(err)
	}
	missing("resource:results")
	missing("resource:reports")
	if err := c.RemoveResourceKind("dataset"); err != nil {
		t.Fatal(err)
	}
	missing("resourcekind:dataset")
}

func TestResourceOperand(t *testing.T) {
	for name, want := range map[string]string{"-h": "-- '-h'", "a;b": "-- 'a;b'", "it's": `-- 'it'\''s'`, "reports": "reports"} {
		if got := resourceOperand(name); got != want {
			t.Errorf("%q: got %q want %q", name, got, want)
		}
	}
}

func TestResourceRefAmbiguousAlias(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASHY_HOME", root)
	t.Setenv("BASHY_RESOURCES_PATH", "")
	c := New(WithRoot(root), WithoutCloudOverlay())
	for _, name := range []string{"one", "two"} {
		if err := c.SaveResource(Resource{Name: name, Aliases: []string{"results"}, Kind: "name"}); err != nil {
			t.Fatal(err)
		}
	}
	g := ref.NewRegistry()
	c.RegisterRefs(g)
	if _, err := g.Resolve("resource:results"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("want ambiguous reference, got %v", err)
	}
	if _, err := g.Resolve("resource:one"); err != nil {
		t.Fatal(err)
	}
}

func TestResourceRefBrokenRecord(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASHY_HOME", root)
	t.Setenv("BASHY_RESOURCES_PATH", "")
	t.Setenv("BASHY_RESOURCEKINDS_PATH", "")
	for _, dir := range []string{dirResources, dirResourceKinds} {
		path := filepath.Join(root, dir)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "broken.yaml"), []byte("name: ["), 0600); err != nil {
			t.Fatal(err)
		}
	}
	g := ref.NewRegistry()
	RegisterRefs(g, WithRoot(root), WithoutCloudOverlay())
	for _, query := range []string{"resource:broken", "resourcekind:broken"} {
		if _, err := g.Resolve(query); err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Fatalf("%s: want invalid record, got %v", query, err)
		}
	}
}

func TestResourceRefAliasWithAmbiguousCanonicalName(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASHY_HOME", root)
	t.Setenv("BASHY_RESOURCES_PATH", "")
	t.Setenv("BASHY_RESOURCES_DIR", "")
	c := New(WithRoot(root), WithoutCloudOverlay())
	for name, alias := range map[string]string{"alpha": "beta", "beta": "gamma"} {
		if err := c.SaveResource(Resource{Name: name, Aliases: []string{alias}, Kind: "name"}); err != nil {
			t.Fatal(err)
		}
	}
	g := ref.NewRegistry()
	c.RegisterRefs(g)
	for _, term := range []string{"resource:beta", "urn:dhnt:resource:gamma"} {
		if n, err := g.Resolve(term); err == nil || !strings.Contains(err.Error(), "ambiguous") || n.Open != "" {
			t.Fatalf("%s: expected ambiguous lookup without open command, got %+v, %v", term, n, err)
		}
	}
}
