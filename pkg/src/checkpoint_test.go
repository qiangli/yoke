package src_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/yoke/pkg/shape/slot"
	"github.com/qiangli/yoke/pkg/shape/verify"
	"github.com/qiangli/yoke/pkg/src"
)

func TestCheckpointRestore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture checks use sh")
	}
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SHAPE_CHECKPOINTS", "")
	dir, a, b, c, dev, _, old, _ := s525a10Fixture(t, home)
	const app, who = s525a10App, s525a10Alice
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i, x := range []struct{ rev, name string }{{a, "v1.0.0"}, {b, "v1.4.8"}, {c, "v4.0.2"}} {
		_, err = r.CreateTag(x.name, plumbing.NewHash(x.rev), &gogit.CreateTagOptions{Tagger: &object.Signature{Name: "test", When: time.Unix(int64(i+1), 0)}, Message: fmt.Sprintf("Release %s %s (minor)\n\nRevision: %s\nKind: minor\nPrincipal: %s\n", app, x.name, x.rev, who)})
		if err != nil {
			t.Fatal(err)
		}
	}
	// A plain Git tag and an arbitrary history alias are not checkpoints.
	if _, err = r.CreateTag("v3.1.0", plumbing.NewHash(old), nil); err != nil {
		t.Fatal(err)
	}
	for _, rev := range []string{old, a, b, c, dev} {
		if _, err = src.Activate(home, app, rev, who, src.ActivateOptions{Gate: alwaysPassGate()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = src.Name(home, app, who, old, "prior"); err != nil {
		t.Fatal(err)
	}
	restore := func(ref string) (src.ActivateResult, error) {
		return src.RestoreSealed(context.Background(), home, app, ref, who, src.RestoreSealedOptions{Runner: verify.TrustedRunner{Bin: "/bin/sh", Effects: []string{"read"}}})
	}
	for _, ref := range []string{"0.9.99", "v3.1.0", "prior", old} {
		if _, err = restore(ref); err == nil || !strings.Contains(err.Error(), "bashy shape restore") || !strings.Contains(err.Error(), "v4.0.2") || !strings.Contains(err.Error(), "v1.4.8") || !strings.Contains(err.Error(), "v1.0.0") {
			t.Fatalf("restore %q: %v", ref, err)
		}
	}
	for _, x := range []struct{ ref, want string }{{"4.0.2", c}, {"v1.0.0", a}} {
		got, err := restore(x.ref)
		if err != nil || got.Revision != x.want {
			t.Fatalf("restore %s: %+v %v", x.ref, got, err)
		}
	}
	t.Setenv("BASHY_SHAPE_CHECKPOINTS", "1")
	if _, err = restore("v1.4.8"); err == nil {
		t.Fatal("owner limit ignored")
	}
}

func TestCheckpointReleasePrunesBuildOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SHAPE_CHECKPOINTS", "3")
	dir, a, b, c, d, _, _, _ := s525a10Fixture(t, home)
	const app = s525a10App
	store := slot.Store{Home: home, App: app}
	v, err := store.Stage(filepath.Join(dir, "app.txt"), a, "")
	if err != nil {
		t.Fatal(err)
	}
	repo, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	commit, err := repo.CommitObject(plumbing.NewHash(a))
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(home, "shape-cache", app, commit.TreeHash.String())
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	server := filepath.Join(cache, "server")
	if runtime.GOOS == "windows" {
		server += ".exe"
	}
	if err := os.WriteFile(server, []byte("cached server"), 0700); err != nil {
		t.Fatal(err)
	}
	// The name of a build with the console's check carries a version.
	guarded := filepath.Join(cache, "server-0a1b2c3d")
	if err := os.WriteFile(guarded, []byte("cached server"), 0700); err != nil {
		t.Fatal(err)
	}
	var before string
	for i, rev := range []string{a, b, c, d} {
		if _, err = src.Activate(home, app, rev, "host", src.ActivateOptions{Gate: alwaysPassGate()}); err != nil {
			t.Fatal(err)
		}
		h, err := src.History(home, app, "host")
		if err != nil {
			t.Fatal(err)
		}
		before = h.Tip
		if _, err = src.Release(home, app, rev, "host", src.ReleaseOptions{Shared: true}); err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(v.Path); i < 3 && err != nil {
			t.Fatalf("pruned early: %v", err)
		}
	}
	if _, err = os.Stat(v.Path); !os.IsNotExist(err) {
		t.Fatalf("old checkpoint build survived: %v", err)
	}
	if _, err = os.Stat(server); !os.IsNotExist(err) {
		t.Fatalf("old server build survived: %v", err)
	}
	if _, err = os.Stat(guarded); !os.IsNotExist(err) {
		t.Fatalf("old guarded server build survived: %v", err)
	}
	h, err := src.History(home, app, "host")
	if err != nil || h.Tip != before || len(h.Entries) != 4 || len(h.Releases) != 4 || len(h.Checkpoints) != 3 {
		t.Fatalf("release rewrote history: %+v %v", h, err)
	}
	if _, err = src.Restore(home, app, a, "host", src.RestoreOptions{Gate: alwaysPassGate()}); err == nil {
		t.Fatal("pruned checkpoint restorable by SHA")
	}
}

// Shared builds survive label eviction while another version references the
// bytes. A second principal's current selection protects its build too.
func TestCheckpointSharedBuilds(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_SHAPE_CHECKPOINTS", "1")
	dir, a, b, c, _, _, _, _ := s525a10Fixture(t, home)
	const app = s525a10App
	slots := slot.Store{Home: home, App: app}
	for _, rev := range []string{a, b} {
		if _, err := slots.Stage(filepath.Join(dir, "app.txt"), rev, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := src.Activate(home, app, b, s525a10Bob, src.ActivateOptions{Gate: alwaysPassGate()}); err != nil {
		t.Fatal(err)
	}
	for _, rev := range []string{a, b, c} {
		if _, err := src.Release(home, app, rev, "host", src.ReleaseOptions{Shared: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := slots.Restore(a); err != slot.ErrUnknownVersion {
		t.Fatalf("old build alias survived: %v", err)
	}
	if _, err := slots.Restore(b); err != nil {
		t.Fatalf("shared bytes were removed: %v", err)
	}
}
