package src_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/src"
)

// An installed app gets a file the release changed: in its base, and in a
// version somebody shaped, whose other files stay theirs.
func TestReplaceShippedFile(t *testing.T) {
	const app, path, who = "grid", "adapter/main.go", "device:alice"
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	file := src.ShippedFile{Path: path, Data: []byte("new\n"), Was: []string{sum("older\n"), sum("old\n")}}
	pass := state.GateFunc(func(string, string, string) (state.EvidenceRef, error) {
		return state.EvidenceRef{Verdict: "pass", EvidenceID: "t"}, nil
	})
	// install seeds the base, then lets alice run a version with her own page.
	install := func(t *testing.T, base, mine string) string {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("BASHY_HOME", home)
		dir := filepath.Join(home, "src", app)
		write := func(root, adapter, page string) error {
			for name, text := range map[string]string{"shaped.json": "{}\n", "index.html": page, path: adapter} {
				to := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(to, []byte(text), 0o644); err != nil {
					return err
				}
			}
			return nil
		}
		hers, err := fleet.SeedShapedSource(dir, "hers", func(r string) error { return write(r, mine, "alice\n") })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fleet.SeedShapedSource(dir, "base", func(r string) error { return write(r, base, "shipped\n") }); err != nil {
			t.Fatal(err)
		}
		if _, err := src.Activate(home, app, hers, who, src.ActivateOptions{Gate: pass}); err != nil {
			t.Fatal(err)
		}
		return home
	}
	running := func(t *testing.T, home string) string {
		st, err := state.OpenAt(home, app, who)
		if err != nil {
			t.Fatal(err)
		}
		s, err := st.Read()
		if err != nil {
			t.Fatal(err)
		}
		return s.ActiveRevision
	}
	show := func(t *testing.T, home, rev, name string) string {
		t.Helper()
		dir, err := src.ResolveCheckout(home, app)
		if err != nil {
			t.Fatal(err)
		}
		r, err := gogit.PlainOpen(dir)
		if err != nil {
			t.Fatal(err)
		}
		h, err := r.ResolveRevision(plumbing.Revision(rev))
		if err != nil {
			t.Fatal(rev, err)
		}
		c, err := r.CommitObject(*h)
		if err != nil {
			t.Fatal(err)
		}
		f, err := c.File(name)
		if err != nil {
			t.Fatal(err)
		}
		text, err := f.Contents()
		if err != nil {
			t.Fatal(err)
		}
		return text
	}

	t.Run("shipped", func(t *testing.T) {
		home := install(t, "old\n", "older\n")
		store, _ := state.OpenAt(home, app, who)
		if err := store.WriteData("rows", []byte("kept")); err != nil {
			t.Fatal(err)
		}
		before := running(t, home)
		got, err := src.ReplaceShippedFile(home, app, file)
		if err != nil || !slices.Equal(got.Replaced, []string{"base", who}) || len(got.Changed) != 0 {
			t.Fatalf("%+v %v", got, err)
		}
		rev := running(t, home)
		for name, want := range map[string]string{path: "new\n", "index.html": "alice\n"} {
			if s := show(t, home, rev, name); s != want {
				t.Errorf("alice's %s = %q", name, s)
			}
		}
		if a, p := show(t, home, "pristine", path), show(t, home, "pristine", "index.html"); a != "new\n" || p != "shipped\n" {
			t.Errorf("base: %q %q", a, p)
		}
		if b, err := store.ReadData("rows"); err != nil || string(b) != "kept" {
			t.Errorf("data: %q %v", b, err)
		}
		if got, err = src.ReplaceShippedFile(home, app, file); err != nil || len(got.Replaced) != 0 {
			t.Errorf("a second run changed something: %+v %v", got, err)
		}
		if _, err := src.Restore(home, app, before, who, src.RestoreOptions{Gate: pass}); err != nil || show(t, home, running(t, home), path) != "older\n" {
			t.Errorf("undo does not return to %s: %v", before, err)
		}
	})
	for name, c := range map[string]struct{ base, mine, who string }{
		"changed version": {"old\n", "alice's own\n", who},
		"changed base":    {"the host's own\n", "old\n", "base"},
	} {
		t.Run(name, func(t *testing.T) {
			home := install(t, c.base, c.mine)
			before := running(t, home)
			got, err := src.ReplaceShippedFile(home, app, file)
			if err == nil || !strings.Contains(err.Error(), c.who) || len(got.Replaced) != 0 {
				t.Fatalf("%+v %v", got, err)
			}
			if running(t, home) != before || show(t, home, "pristine", path) != c.base {
				t.Fatal("a refused update wrote something")
			}
			all := file
			all.Replace = true
			if got, err = src.ReplaceShippedFile(home, app, all); err != nil || len(got.Replaced) != 2 {
				t.Fatalf("%+v %v", got, err)
			}
			if show(t, home, running(t, home), path) != "new\n" {
				t.Fatal("not replaced on request")
			}
		})
	}
}
