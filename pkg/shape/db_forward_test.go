// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package shape

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/yoke/pkg/shape/state"
	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
	"github.com/qiangli/yoke/pkg/src"
)

func TestAutoIncidentUndoAcrossDatabaseChangeRefused(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	dir := filepath.Join(home, "src", "local", "hello")
	for _, d := range []string{"public", "checks"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"public/index.html": "<h1>Hello</h1>\n",
		"contract.bsh":      "@effects(\"read\")\n",
		"checks/smoke.bsh":  "test -s public/index.html\n",
	}
	for rel, body := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.AddWithOptions(&gogit.AddOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	baseHash, err := wt.Commit("baseline", &gogit.CommitOptions{
		Author: &object.Signature{Name: "owner", Email: "alice@example.test", When: time.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("pristine"), baseHash)); err != nil {
		t.Fatal(err)
	}

	runner := specRunner(t)
	del := &fakeMemberDelegate{edit: func(work, task string) error {
		if err := os.MkdirAll(filepath.Join(work, "migrations"), 0o700); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(work, "migrations", "001_init.sql"), []byte("create table items (id int);\n"), 0o600)
	}}
	var notices []Notice
	svc := Service{
		App: App{Name: "hello", SourceDir: dir, Owner: "alice"},
		Options: Options{
			Home:      home,
			Delegate:  del,
			Verifier:  ProductionVerifier{Home: home, Runner: runner},
			Activator: &ProductionActivator{Home: home},
			Notify:    func(_ context.Context, n Notice) error { notices = append(notices, n); return nil },
		},
	}

	ctx := context.Background()
	owner := Caller{Principal: "alice", Actor: "alice", RepresentedUser: "alice", Tier: "owner"}
	if err := svc.SetLevel(owner, "", LevelAuto); err != nil {
		t.Fatal(err)
	}
	// Make an auto-activated database change directly via Wish+Verify+Approve+WriteAutoActivation
	// (using AutoDecide with Effects reading "read").
	svc.Options.Effects = func(context.Context, string, string) ([]string, error) { return []string{"read"}, nil }
	cand, err := svc.Wish(ctx, owner, Wish{Request: "Add items table", Source: Source{Kind: "human"}})
	if err != nil || cand.Status != Approved {
		t.Fatalf("setup auto wish = %+v, err=%v", cand, err)
	}
	stBefore, err := state.OpenAt(home, "hello", "alice")
	if err != nil {
		t.Fatal(err)
	}
	stateBefore, err := stBefore.Read()
	if err != nil {
		t.Fatal(err)
	}
	histBefore, err := src.History(home, "hello", "alice")
	if err != nil {
		t.Fatal(err)
	}

	// Now an incident arrives: AutoIncident must refuse to undo across the migration and change nothing.
	out, err := svc.AutoIncident(ctx, "inc-db-1")
	if err == nil || !strings.Contains(err.Error(), "Add items table") || !strings.Contains(err.Error(), "migrations/001_init.sql") || !strings.Contains(err.Error(), "forward") {
		t.Fatalf("AutoIncident across DB change = %+v, err=%v", out, err)
	}
	stateAfter, err := stBefore.Read()
	if err != nil {
		t.Fatal(err)
	}
	if stateAfter.ActiveRevision != stateBefore.ActiveRevision || stateAfter.LastKnownGood != stateBefore.LastKnownGood {
		t.Fatalf("state changed after refused AutoIncident: before=%+v after=%+v", stateBefore, stateAfter)
	}
	histAfter, err := src.History(home, "hello", "alice")
	if err != nil || histAfter.Tip != histBefore.Tip {
		t.Fatalf("history tip changed after refused AutoIncident: before=%s after=%s", histBefore.Tip, histAfter.Tip)
	}
	autoAct, ok, err := state.ReadAutoActivation(home, "hello")
	if err != nil || !ok || autoAct.Undone {
		t.Fatalf("auto activation marked undone after refusal: ok=%v act=%+v err=%v", ok, autoAct, err)
	}
	_ = shapeverify.VersionSpec
}
