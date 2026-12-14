package todo

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/issue"
)

func TestEditSchedulingData(t *testing.T) {
	st := RepoStore(t.TempDir())
	sf := func() (*issue.Store, string, error) { return st, "repo", nil }
	add := func(name string) string {
		it, err := Add(st, name, "", "p1", nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		return it.ID
	}
	a, b, c := add("first"), add("second"), add("third")
	edit := func(args ...string) error {
		cmd := newEditCmd(sf)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs(args)
		return cmd.Execute()
	}
	if err := edit(c, "--depends", a[:8]+","+b, "--resources", "gate,qa", "--points", "5"); err != nil {
		t.Fatal(err)
	}
	if err := edit(c, "--depends", "missing", "--resources", ""); err == nil {
		t.Fatal("missing story accepted")
	}
	if err := edit(c, "--points", "4"); err == nil {
		t.Fatal("invalid size accepted")
	}
	if err := edit(a, "--depends", c); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle error: %v", err)
	}
	check := func(want bool) {
		it, err := ResolveRef(st, c)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{`"depends":["` + a + `","` + b + `"]`, `"resources":["gate","qa"]`, `"points":5`} {
			if strings.Contains(string(raw), field) != want {
				t.Errorf("want %s present=%t, got %s", field, want, raw)
			}
		}
	}
	check(true)
	if err := edit(c, "--depends=", "--resources=", "--points=0"); err != nil {
		t.Fatal(err)
	}
	check(false)
}
