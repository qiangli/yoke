package shape

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	shapestate "github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/src"
)

// The way on that a refused restore names works while the person has no
// version line: import the version's files, accept, approve.
func TestRefusedRestoreRouteReachesTheVersion(t *testing.T) {
	svc, home, base := newDBForwardShapeApp(t, false)
	ctx := context.Background()
	const person, app = "alice@example.test", "dbapp"
	owner := Caller{Principal: person, Actor: "alice", RepresentedUser: person, Tier: "owner"}

	dir := svc.App.SourceDir
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	const migration = "supabase/migrations/001_posts.sql"
	full := filepath.Join(dir, filepath.FromSlash(migration))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("create table posts (id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add(migration); err != nil {
		t.Fatal(err)
	}
	target, err := wt.Commit("posts", &gogit.CommitOptions{Author: &object.Signature{Name: "owner", Email: person, When: time.Now()}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Release(home, app, target.String(), person, src.ReleaseOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := wt.Reset(&gogit.ResetOptions{Mode: gogit.HardReset, Commit: plumbing.NewHash(base)}); err != nil {
		t.Fatal(err)
	}

	gate := shapestate.GateFunc(func(string, string, string) (shapestate.EvidenceRef, error) {
		return shapestate.EvidenceRef{Verdict: "pass", EvidenceID: "e"}, nil
	})
	_, err = src.Restore(home, app, target.String(), person, src.RestoreOptions{Gate: gate})
	if !errors.Is(err, ErrDatabaseAcceptanceRequired) {
		t.Fatalf("Restore = %v", err)
	}
	for _, step := range []string{"git clone", "bashy shape wish dbapp --from", "bashy shape accept-db dbapp", "bashy shape approve dbapp"} {
		if !strings.Contains(err.Error(), step) {
			t.Fatalf("refusal does not name %q: %v", step, err)
		}
	}
	files := filepath.Join(t.TempDir(), "version")
	clone, err := gogit.PlainClone(files, false, &gogit.CloneOptions{URL: dir})
	if err != nil {
		t.Fatal(err)
	}
	cwt, err := clone.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := cwt.Checkout(&gogit.CheckoutOptions{Hash: target}); err != nil {
		t.Fatal(err)
	}
	c, err := svc.Import(ctx, owner, Wish{Request: "Take the posts version"}, files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AcceptDatabaseChange(ctx, owner, c.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Approve(ctx, owner, c.ID); err != nil || got.Status != Approved {
		t.Fatalf("Approve = %+v, %v", got, err)
	}
}
