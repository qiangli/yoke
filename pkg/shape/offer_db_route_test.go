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

// The way on that a refused adoption names works: preview the offer, import
// the preview as a candidate, accept its database change, approve.
func TestRefusedAdoptRouteReachesTheOffer(t *testing.T) {
	svc, home, base := newDBForwardShapeApp(t, false)
	ctx := context.Background()
	const person, app = "alice@example.test", "dbapp"
	owner := Caller{Principal: person, Actor: "alice", RepresentedUser: person, Tier: "owner"}
	store, err := shapestate.OpenAt(home, app, person)
	if err != nil {
		t.Fatal(err)
	}
	// The adopter runs a version of their own before the offer exists.
	if err := store.SetActive(shapestate.State{}, base, shapestate.Switch{}); err != nil {
		t.Fatal(err)
	}

	dir := svc.App.SourceDir
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		"supabase/migrations/001_posts.sql": "create table posts (id int);\n",
		"shape.yaml":                        "schema_version: bashy-shape-feature-v1\nid: posts\norigin: " + person + "\nbase_app: " + app + "\nrevision: v1\n",
	} {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(rel); err != nil {
			t.Fatal(err)
		}
	}
	h, err := wt.Commit("offer posts", &gogit.CommitOptions{Author: &object.Signature{Name: "owner", Email: person, When: time.Now()}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Release(home, app, h.String(), person, src.ReleaseOptions{Shared: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Offer(home, app, h.String(), person, src.OfferOptions{To: []string{person}}); err != nil {
		t.Fatal(err)
	}

	_, err = src.Adopt(home, app, "posts", person, src.AdoptOptions{})
	if !errors.Is(err, ErrDatabaseAcceptanceRequired) {
		t.Fatalf("Adopt = %v", err)
	}
	for _, step := range []string{"bashy shape adopt dbapp posts --preview", "bashy shape wish dbapp --from", "bashy shape accept-db dbapp", "bashy shape approve dbapp"} {
		if !strings.Contains(err.Error(), step) {
			t.Fatalf("refusal does not name %q: %v", step, err)
		}
	}
	preview, err := src.Adopt(home, app, "posts", person, src.AdoptOptions{Preview: true})
	if err != nil {
		t.Fatal(err)
	}
	c, err := svc.Import(ctx, owner, Wish{Request: "Take the offered posts"}, preview.PreviewDir)
	if err != nil {
		t.Fatal(err)
	}
	if c.DatabaseChange == nil {
		t.Fatalf("candidate does not show the database change: %+v", c)
	}
	if _, err := svc.AcceptDatabaseChange(ctx, owner, c.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Approve(ctx, owner, c.ID); err != nil || got.Status != Approved {
		t.Fatalf("Approve = %+v, %v", got, err)
	}
	active, err := svc.active(person)
	if err != nil || active == base {
		t.Fatalf("active = %s, %v", active, err)
	}
	// Reopen: the activation brought new objects in.
	if r, err = gogit.PlainOpen(dir); err != nil {
		t.Fatal(err)
	}
	commit, err := r.CommitObject(plumbing.NewHash(active))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := commit.File("supabase/migrations/001_posts.sql"); err != nil {
		t.Fatalf("offered migration is not in the active version: %v", err)
	}
}
