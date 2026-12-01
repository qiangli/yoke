package atlas

import (
	"reflect"
	"slices"
	"testing"
)

// Every typed tool names a real verb, declares effects from the vocabulary
// and from its verb's set, and gates only what it declares. Reads and the
// budget-admitted wish gate nothing; activation and undo gate destroy.
func TestTypedToolsAreConsistent(t *testing.T) {
	gated := map[string][]string{"shape_approve": {EffDestroy}, "shape_undo": {EffDestroy}}
	seen := map[string]bool{}
	for _, tool := range TypedTools() {
		if seen[tool.Name] {
			t.Errorf("%s is listed twice", tool.Name)
		}
		seen[tool.Name] = true
		entry, ok := Lookup(tool.Verb)
		if !ok {
			t.Fatalf("%s: verb %q is not in the atlas", tool.Name, tool.Verb)
		}
		if len(tool.Effects) == 0 {
			t.Errorf("%s declares no effects", tool.Name)
		}
		for _, e := range tool.Effects {
			if !slices.Contains(entry.Effects, e) {
				t.Errorf("%s: effect %q is outside %s's set %v", tool.Name, e, tool.Verb, entry.Effects)
			}
		}
		for _, e := range tool.Gated {
			if !slices.Contains(tool.Effects, e) {
				t.Errorf("%s gates %q without declaring it", tool.Name, e)
			}
		}
		if !reflect.DeepEqual(tool.Gated, gated[tool.Name]) {
			t.Errorf("%s gates %v, want %v", tool.Name, tool.Gated, gated[tool.Name])
		}
	}
	for _, name := range []string{"shape_list", "shape_show", "shape_diff", "shape_wish", "shape_preview", "shape_verify", "shape_approve", "shape_undo"} {
		if !seen[name] {
			t.Errorf("%s is missing", name)
		}
	}
	// The inspection tools change nothing: no write, destroy, spend or persist.
	for _, name := range []string{"shape_list", "shape_show", "shape_diff", "shape_preview", "shape_verify"} {
		tool, _ := LookupTypedTool(name)
		for _, e := range tool.Effects {
			if e != EffRead && e != EffExec {
				t.Errorf("%s declares %q; an inspection tool reads (and may run the verifier or a preview)", name, e)
			}
		}
	}
}

func TestTypedToolArgv(t *testing.T) {
	show, _ := LookupTypedTool("shape_show")
	if got, want := show.Argv("notes", "ab12"), []string{"shape", "show", "notes", "ab12", "--json"}; !reflect.DeepEqual(got, want) {
		t.Errorf("show argv = %v, want %v", got, want)
	}
	undo, _ := LookupTypedTool("shape_undo")
	if got, want := undo.Argv("notes", "ignored"), []string{"shape", "undo", "notes", "--json"}; !reflect.DeepEqual(got, want) {
		t.Errorf("undo argv = %v, want %v", got, want)
	}
	if _, ok := LookupTypedTool("shape_reject"); ok {
		t.Error("shape_reject is not a typed tool")
	}
}
