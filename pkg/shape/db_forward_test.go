// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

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
	cand, err := svc.Import(ctx, owner, Wish{Request: "Add items table"}, func() string {
		ws := t.TempDir()
		copyDir(t, dir, ws)
		_ = os.MkdirAll(filepath.Join(ws, "migrations"), 0o700)
		_ = os.WriteFile(filepath.Join(ws, "migrations", "001_init.sql"), []byte("create table items (id int);\n"), 0o600)
		return ws
	}())
	if err != nil {
		t.Fatal(err)
	}
	if cand.Status == Approved {
		t.Fatalf("autonomy must not auto-activate a database migration change")
	}
	if _, err := svc.AcceptDatabaseChange(ctx, owner, cand.ID); err != nil {
		t.Fatal(err)
	}
	approved, err := svc.Approve(ctx, owner, cand.ID)
	if err != nil || approved.Status != Approved {
		t.Fatalf("approve = %+v, err=%v", approved, err)
	}
	if err := state.WriteAutoActivation(home, state.AutoActivation{App: "hello", Candidate: approved.ID, Rev: approved.Rev, Base: approved.BaseRev, Line: "alice"}); err != nil {
		t.Fatal(err)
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

func copyDir(t *testing.T, srcDir, dstDir string) {
	t.Helper()
	err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil || rel == "." {
			return err
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func newDBForwardShapeApp(t *testing.T, withInitMigration bool) (Service, string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	dir := filepath.Join(home, "src", "local", "dbapp")
	for _, d := range []string{"public", "checks"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"public/index.html": "<h1>DB App</h1>\n",
		"contract.bsh":      "@effects(\"read\")\n",
		"checks/smoke.bsh":  "test -s public/index.html\n",
		"shaped.json":       `{"scopes":{"approve":{"circles":["approvers"]},"shape":{"circles":["approvers"]}}}`,
	}
	if withInitMigration {
		files["supabase/migrations/001_init.sql"] = "create table init (id int);\n"
	}
	for rel, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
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
	svc := Service{
		App: App{Name: "dbapp", SourceDir: dir, Owner: "alice@example.test"},
		Options: Options{
			Home:      home,
			Verifier:  ProductionVerifier{Home: home, Runner: runner},
			Activator: &ProductionActivator{Home: home},
		},
	}
	return svc, home, baseHash.String()
}

func TestDatabaseChangeMarkedBeforeApprovalAndNamesTool(t *testing.T) {
	svc, _, _ := newDBForwardShapeApp(t, false)
	ctx := context.Background()
	owner := Caller{Principal: "alice@example.test", Actor: "alice", RepresentedUser: "alice@example.test", Tier: "owner"}

	ws := t.TempDir()
	copyDir(t, svc.App.SourceDir, ws)
	if err := os.MkdirAll(filepath.Join(ws, "supabase", "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "supabase", "migrations", "001_users.sql"), []byte("create table users (id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cand, err := svc.Import(ctx, owner, Wish{Request: "Add users table"}, ws)
	if err != nil {
		t.Fatal(err)
	}
	checkMark := func(c Candidate, stage string) {
		t.Helper()
		if c.DatabaseChange == nil {
			t.Fatalf("%s: missing DatabaseChange", stage)
		}
		if c.DatabaseChange.Notice != "changes the database, cannot be undone" {
			t.Fatalf("%s: notice = %q", stage, c.DatabaseChange.Notice)
		}
		if !strings.Contains(c.DatabaseChange.Message, "changes the database, cannot be undone") ||
			!strings.Contains(c.DatabaseChange.Message, "supabase db push") ||
			!strings.Contains(c.DatabaseChange.Message, "common migration folders only") ||
			!strings.Contains(c.DatabaseChange.Message, "do not treat this change as working without running that tool") {
			t.Fatalf("%s: message = %q", stage, c.DatabaseChange.Message)
		}
	}
	checkMark(cand, "Import")

	shown, err := svc.Show(ctx, owner, cand.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkMark(shown, "Show")

	verified, err := svc.Verify(ctx, owner, cand.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkMark(verified, "Verify")
	if verified.Verdict == nil || !strings.Contains(verified.Verdict.Detail, "supabase db push") {
		t.Fatalf("verified verdict detail does not name project tool: %+v", verified.Verdict)
	}

	// Even when no recognized migration is flagged (e.g. a non-standard folder),
	// the detection limitation is still shown to the person deciding.
	wsOther := t.TempDir()
	copyDir(t, svc.App.SourceDir, wsOther)
	if err := os.MkdirAll(filepath.Join(wsOther, "db", "custom"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsOther, "db", "custom", "001.sql"), []byte("create table custom(id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nonFlagged, err := svc.Import(ctx, owner, Wish{Request: "Add custom SQL"}, wsOther)
	if err != nil {
		t.Fatal(err)
	}
	if nonFlagged.DatabaseChange != nil {
		t.Fatalf("unexpected DatabaseChange for non-standard path: %+v", nonFlagged.DatabaseChange)
	}
	if !strings.Contains(nonFlagged.DatabaseScope, "it can miss others") {
		t.Fatalf("missing detection limitation on non-flagged candidate: %q", nonFlagged.DatabaseScope)
	}
	verifiedOther, err := svc.Verify(ctx, owner, nonFlagged.ID)
	if err != nil {
		t.Fatal(err)
	}
	if verifiedOther.Verdict == nil || !strings.Contains(verifiedOther.Verdict.Detail, "it can miss others") {
		t.Fatalf("verified non-flagged verdict detail missing detection limitation: %+v", verifiedOther.Verdict)
	}
}

func TestDatabaseChangeRequiresAcceptancePerChange(t *testing.T) {
	svc, _, base := newDBForwardShapeApp(t, true)
	ctx := context.Background()
	owner := Caller{Principal: "alice@example.test", Actor: "alice", RepresentedUser: "alice@example.test", Tier: "owner"}

	// Even with autonomy set to auto, a database migration change must wait for acceptance.
	if err := svc.SetLevel(owner, "", LevelAuto); err != nil {
		t.Fatal(err)
	}
	svc.Options.Effects = func(context.Context, string, string) ([]string, error) { return []string{"read"}, nil }

	ws1 := t.TempDir()
	copyDir(t, svc.App.SourceDir, ws1)
	if err := os.MkdirAll(filepath.Join(ws1, "supabase", "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws1, "supabase", "migrations", "002_posts.sql"), []byte("create table posts (id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c1, err := svc.Import(ctx, owner, Wish{Request: "Add posts table"}, ws1)
	if err != nil {
		t.Fatal(err)
	}
	if c1.Status == Approved {
		t.Fatalf("autonomy auto-approved a database migration change without acceptance: %+v", c1)
	}
	if active, _ := svc.active("alice@example.test"); active != base {
		t.Fatalf("active moved before acceptance: %s != %s", active, base)
	}

	// Approve before acceptance must refuse.
	if _, err := svc.Approve(ctx, owner, c1.ID); !errors.Is(err, ErrDatabaseAcceptanceRequired) {
		t.Fatalf("Approve without acceptance err = %v, want ErrDatabaseAcceptanceRequired", err)
	}

	// Agent or autonomy cannot accept by itself.
	if _, err := svc.AcceptDatabaseChange(ctx, Caller{Principal: "alice@example.test", Actor: "autonomy", Tier: "owner"}, c1.ID); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("autonomy AcceptDatabaseChange err = %v, want ErrUnauthorized", err)
	}
	if _, err := svc.AcceptDatabaseChange(ctx, Caller{Principal: "alice@example.test", Actor: "agent", Tier: "agent"}, c1.ID); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("agent tier AcceptDatabaseChange err = %v, want ErrUnauthorized", err)
	}

	// Owner accepts c1 and approves it.
	accepted, err := svc.AcceptDatabaseChange(ctx, owner, c1.ID)
	if err != nil || accepted.DatabaseAcceptance == nil || accepted.DatabaseAcceptance.Rev != c1.Rev {
		t.Fatalf("owner AcceptDatabaseChange = %+v, err=%v", accepted, err)
	}
	approved1, err := svc.Approve(ctx, owner, c1.ID)
	if err != nil || approved1.Status != Approved {
		t.Fatalf("Approve after acceptance = %+v, err=%v", approved1, err)
	}

	// Second change c2 adding 003_comments.sql requires its own acceptance; c1's acceptance does not carry over.
	ws2 := t.TempDir()
	copyDir(t, svc.App.SourceDir, ws2)
	if err := os.MkdirAll(filepath.Join(ws2, "supabase", "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws2, "supabase", "migrations", "002_posts.sql"), []byte("create table posts (id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws2, "supabase", "migrations", "003_comments.sql"), []byte("create table comments (id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c2, err := svc.Import(ctx, owner, Wish{Request: "Add comments table"}, ws2)
	if err != nil {
		t.Fatal(err)
	}
	if c2.hasAcceptedDatabaseChange() {
		t.Fatalf("c2 unexpectedly accepted: %+v", c2.DatabaseAcceptance)
	}
	if _, err := svc.Approve(ctx, owner, c2.ID); !errors.Is(err, ErrDatabaseAcceptanceRequired) {
		t.Fatalf("c2 Approve without own acceptance err = %v", err)
	}

	// Editing an already-approved migration file (001_init.sql) must be refused on Verify, AcceptDatabaseChange, and Approve.
	wsEdit := t.TempDir()
	copyDir(t, svc.App.SourceDir, wsEdit)
	if err := os.MkdirAll(filepath.Join(wsEdit, "supabase", "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsEdit, "supabase", "migrations", "002_posts.sql"), []byte("create table posts (id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsEdit, "supabase", "migrations", "001_init.sql"), []byte("create table init (id bigint);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cEdit, err := svc.Import(ctx, owner, Wish{Request: "Edit old migration"}, wsEdit)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Verify(ctx, owner, cEdit.ID); !errors.Is(err, ErrVerification) || got.Verdict == nil || !strings.Contains(got.Verdict.Detail, "already approved migration file may not be edited") {
		t.Fatalf("Verify edited migration = %+v, err=%v", got.Verdict, err)
	}
	if _, err := svc.AcceptDatabaseChange(ctx, owner, cEdit.ID); !errors.Is(err, ErrApprovedMigrationEdited) {
		t.Fatalf("AcceptDatabaseChange edited migration err = %v, want ErrApprovedMigrationEdited", err)
	}
	if _, err := svc.Approve(ctx, owner, cEdit.ID); !errors.Is(err, ErrApprovedMigrationEdited) {
		t.Fatalf("Approve edited migration err = %v, want ErrApprovedMigrationEdited", err)
	}

	// Updating mutable prisma/schema.prisma alongside a new prisma migration passes Verify,
	// requires acceptance, and approves once accepted.
	wsPrisma := t.TempDir()
	copyDir(t, svc.App.SourceDir, wsPrisma)
	if err := os.MkdirAll(filepath.Join(wsPrisma, "supabase", "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsPrisma, "supabase", "migrations", "002_posts.sql"), []byte("create table posts (id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wsPrisma, "prisma", "migrations", "20270102_tags"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsPrisma, "prisma", "migrations", "20270102_tags", "migration.sql"), []byte("create table tags (id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsPrisma, "prisma", "schema.prisma"), []byte("model Tag { id Int @id }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cPrisma1, err := svc.Import(ctx, owner, Wish{Request: "Initial prisma schema"}, wsPrisma)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AcceptDatabaseChange(ctx, owner, cPrisma1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, owner, cPrisma1.ID); err != nil {
		t.Fatalf("approve initial prisma schema: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(wsPrisma, "prisma", "migrations", "20270103_labels"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsPrisma, "prisma", "migrations", "20270103_labels", "migration.sql"), []byte("create table labels (id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsPrisma, "prisma", "schema.prisma"), []byte("model Tag { id Int @id }\nmodel Label { id Int @id }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cPrisma2, err := svc.Import(ctx, owner, Wish{Request: "Update schema.prisma with new migration"}, wsPrisma)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Verify(ctx, owner, cPrisma2.ID); err != nil {
		t.Fatalf("Verify new migration + updated schema.prisma failed: %v", err)
	}
	if _, err := svc.Approve(ctx, owner, cPrisma2.ID); !errors.Is(err, ErrDatabaseAcceptanceRequired) {
		t.Fatalf("Approve before accept-db for schema.prisma err = %v", err)
	}
	if _, err := svc.AcceptDatabaseChange(ctx, owner, cPrisma2.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Approve(ctx, owner, cPrisma2.ID); err != nil || got.Status != Approved {
		t.Fatalf("Approve after accept-db for schema.prisma = %+v, err=%v", got, err)
	}
}
