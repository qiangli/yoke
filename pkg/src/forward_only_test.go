// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package src_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/yoke/pkg/fleet"
	shapegate "github.com/qiangli/yoke/pkg/shape/gate"
	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/shape/verify"
	"github.com/qiangli/yoke/pkg/src"
)

func TestForwardOnlyUndoAndRestore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	runner := verify.TrustedRunner{Bin: nativeFixtureShell(t), Effects: []string{"read"}}
	cat := fleet.New(fleet.WithRoot(filepath.Join(home, "registry")), fleet.WithoutCloudOverlay())
	app, err := fleet.NewBlankShapedApp(cat, fleet.App{Name: "dbapp", Label: "DB App"})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := gogit.PlainOpen(app.Source)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	v0 := head.Hash().String()

	writeAndCommit := func(rel, body, msg string) string {
		t.Helper()
		full := filepath.Join(app.Source, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(rel); err != nil {
			t.Fatal(err)
		}
		h, err := wt.Commit(msg, &gogit.CommitOptions{Author: &object.Signature{Name: "fixture", Email: "fixture@example.invalid", When: time.Now()}})
		if err != nil {
			t.Fatal(err)
		}
		return h.String()
	}

	activate := func(base, rev, req string) {
		t.Helper()
		proof, e := verify.Run(context.Background(), verify.Options{
			Home: home, RepoDir: app.Source, BaseSHA: base, CandidateSHA: rev, Principal: "alice", Runner: runner,
		})
		if e != nil || !proof.Passed() {
			t.Fatalf("verify %s: %v %+v", req, e, proof.Record)
		}
		// The person's acceptance, as the shape service records it.
		var accepted *state.DatabaseAcceptance
		if d, _ := verify.DiffMigrations(app.Source, base, rev); d.Any() {
			accepted = &state.DatabaseAcceptance{Rev: rev, Files: d.All(), By: "alice"}
		}
		if _, e := src.Activate(home, app.Name, rev, "alice", src.ActivateOptions{
			ExpectedBase: base, Gate: shapegate.New(home, proof.Path), Request: req, Accepted: accepted,
		}); e != nil {
			t.Fatalf("activate %s: %v", req, e)
		}
	}

	// v1 adds a migration; v2 edits only UI after v1.
	v1 := writeAndCommit("migrations/001_users.sql", "create table users (id int);\n", "add users table")
	v2 := writeAndCommit("public/index.html", "<!doctype html><h1>v2</h1>\n", "update heading")

	activate(v0, v1, "Add users table")

	readState := func() state.State {
		t.Helper()
		s, e := state.OpenAt(home, app.Name, "alice")
		if e != nil {
			t.Fatal(e)
		}
		st, e := s.Read()
		if e != nil {
			t.Fatal(e)
		}
		return st
	}
	assertNothingChanged := func(wantActive, wantLast, wantTip string) {
		t.Helper()
		st := readState()
		if st.ActiveRevision != wantActive || st.LastKnownGood != wantLast {
			t.Fatalf("state changed on refusal: active=%s (want %s), last=%s (want %s)", st.ActiveRevision, wantActive, st.LastKnownGood, wantLast)
		}
		h, e := src.History(home, app.Name, "alice")
		if e != nil || h.Tip != wantTip {
			t.Fatalf("history tip changed on refusal: tip=%s (want %s), err=%v", h.Tip, wantTip, e)
		}
	}

	hBefore, err := src.History(home, app.Name, "alice")
	if err != nil {
		t.Fatal(err)
	}

	// UndoSealed across v1 (which added migrations/001_users.sql) must refuse and change nothing.
	if _, err := src.UndoSealed(context.Background(), home, app.Name, "alice", src.RestoreSealedOptions{Runner: runner}); err == nil ||
		!strings.Contains(err.Error(), "Add users table") ||
		!strings.Contains(err.Error(), "migrations/001_users.sql") ||
		!strings.Contains(err.Error(), "forward") ||
		!strings.Contains(err.Error(), "it can miss others") {
		t.Fatalf("UndoSealed across DB change err = %v", err)
	}
	assertNothingChanged(v1, v0, hBefore.Tip)

	// RestoreSealed to v0 across v1 must refuse and change nothing.
	if _, err := src.RestoreSealed(context.Background(), home, app.Name, v0, "alice", src.RestoreSealedOptions{Runner: runner}); err == nil ||
		!strings.Contains(err.Error(), "Add users table") {
		t.Fatalf("RestoreSealed across DB change err = %v", err)
	}
	assertNothingChanged(v1, v0, hBefore.Tip)

	// Direct src.Restore to v0 across v1 must refuse and change nothing.
	if _, err := src.Restore(home, app.Name, v0, "alice", src.RestoreOptions{Gate: shapegate.New(home, "")}); err == nil ||
		!strings.Contains(err.Error(), "Add users table") {
		t.Fatalf("Restore across DB change err = %v", err)
	}
	assertNothingChanged(v1, v0, hBefore.Tip)

	// CheckProgramRestore to v0 across v1 must refuse.
	if err := src.CheckProgramRestore(home, app.Name, "alice", v0); err == nil ||
		!strings.Contains(err.Error(), "Add users table") {
		t.Fatalf("CheckProgramRestore across DB change err = %v", err)
	}

	// Now activate v2 (UI only, no migration change) on top of v1.
	activate(v1, v2, "Update heading")
	hAtV2, err := src.History(home, app.Name, "alice")
	if err != nil {
		t.Fatal(err)
	}

	// Restoring v0 across v1 from v2 must still refuse and leave v2 active.
	if _, err := src.RestoreSealed(context.Background(), home, app.Name, v0, "alice", src.RestoreSealedOptions{Runner: runner}); err == nil ||
		!strings.Contains(err.Error(), "Add users table") {
		t.Fatalf("RestoreSealed to v0 from v2 err = %v", err)
	}
	assertNothingChanged(v2, v1, hAtV2.Tip)

	// Undoing v2 back to v1 (no DB change between v1 and v2) must succeed!
	undone, err := src.UndoSealed(context.Background(), home, app.Name, "alice", src.RestoreSealedOptions{Runner: runner})
	if err != nil {
		t.Fatalf("undo non-DB change after older DB change failed: %v", err)
	}
	if undone.Revision != v1 || readState().ActiveRevision != v1 {
		t.Fatalf("after non-DB undo: undone=%+v state=%+v", undone, readState())
	}
}

func TestSourceUndoAndRevertForwardOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	_, pristine := seedFixture(t, home)
	fetchAt(t, home, pristine)
	reviewWaiver(t, home)
	dir := destOf(home)
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := r.Config()
	if err != nil {
		t.Fatal(err)
	}
	cfg.User.Name, cfg.User.Email = m2AuthorName, m2AuthorEmail
	if err := r.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}

	// PR 1 adds a migration; PR 2 adds a non-migration file.
	if err := src.CreateBranch(home, "yoke", "pr1-mig"); err != nil {
		t.Fatal(err)
	}
	writeWork(t, dir, "migrations/001.sql", "create table plants(id int);\n")
	commitWork(t, dir, "add plants migration")
	pr1, err := src.OpenPR(home, "yoke", "pr1-mig", "add plants migration", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.MergePR(home, pr1.ID); err != nil {
		t.Fatal(err)
	}

	if err := src.CreateBranch(home, "yoke", "pr2-doc"); err != nil {
		t.Fatal(err)
	}
	writeWork(t, dir, "NOTES.txt", "ok\n")
	commitWork(t, dir, "add notes")
	pr2, err := src.OpenPR(home, "yoke", "pr2-doc", "add notes", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.MergePR(home, pr2.ID); err != nil {
		t.Fatal(err)
	}

	// Undoing PR 2 (no migration) succeeds.
	undone2, err := src.UndoLastMergedPR(home, "yoke", "owner")
	if err != nil || undone2.ID != pr2.ID || undone2.State != src.PRStateUndone {
		t.Fatalf("undo non-DB PR2 = %+v, err=%v", undone2, err)
	}

	// Undoing PR 1 (adds migration) refuses and leaves local unchanged.
	before := resolve(t, dir, "local")
	if _, err := src.UndoLastMergedPR(home, "yoke", "owner"); err == nil ||
		!strings.Contains(err.Error(), "migrations/001.sql") ||
		!strings.Contains(err.Error(), "it can miss others") {
		t.Fatalf("UndoLastMergedPR across migration err = %v", err)
	}
	if after := resolve(t, dir, "local"); after != before {
		t.Fatalf("local moved after refused PR undo: %s -> %s", before, after)
	}

	// Revert(apply=true) across a migration on local also refuses and leaves local unchanged.
	if _, err := src.Revert(home, "yoke", true); err == nil || !strings.Contains(err.Error(), "migrations/001.sql") {
		t.Fatalf("Revert(apply=true) across migration err = %v", err)
	}
	if after := resolve(t, dir, "local"); after != before {
		t.Fatalf("local moved after refused Revert: %s -> %s", before, after)
	}
}
