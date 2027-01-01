// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	shapecore "github.com/qiangli/yoke/pkg/shape"
	shape "github.com/qiangli/yoke/pkg/shape/state"
	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
	"github.com/qiangli/yoke/pkg/src"
	"github.com/qiangli/yoke/pkg/websession"
)

func TestShapeHistoryUndoAcrossDatabaseChangeRefused(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	work := filepath.Join(t.TempDir(), "work")
	if err := copyTree(filepath.Join(notesFixture, "app"), work); err != nil {
		t.Fatal(err)
	}
	r, err := gogit.PlainInit(work, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	commit := func(msg string) string {
		t.Helper()
		if err := wt.AddWithOptions(&gogit.AddOptions{All: true}); err != nil {
			t.Fatal(err)
		}
		h, err := wt.Commit(msg, &gogit.CommitOptions{Author: &object.Signature{
			Name: "history-fixture", Email: "history@example.test", When: time.Now(),
		}})
		if err != nil {
			t.Fatal(err)
		}
		return h.String()
	}
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(work, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	base := commit("notes: base")
	write("supabase/migrations/20270101_notes.sql", "create table notes (id int);\n")
	vMig := commit("notes: add notes table")
	write("public/index.html", "<!doctype html><h1>v2</h1>\n")
	vUI := commit("notes: update title")

	source := filepath.Join(home, "src", "local", "notes")
	if _, err := gogit.PlainClone(source, false, &gogit.CloneOptions{URL: work}); err != nil {
		t.Fatal(err)
	}
	sr, err := gogit.PlainOpen(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := sr.Storer.SetReference(plumbing.NewHashReference("refs/heads/pristine", plumbing.NewHash(base))); err != nil {
		t.Fatal(err)
	}

	opts := productionShapeOptions()
	opts.Home, opts.WorkRoot, opts.Runner = home, filepath.Join(t.TempDir(), "shape-work"), shapedFixtureRunner(t)
	opts.Verifier = productionVerifier{home: home, runner: shapeverify.TrustedRunner{Bin: shapedFixtureRunner(t)[0], Effects: []string{"read"}}}
	opts.Activator.(*productionActivator).home = home
	panel := Panel{Name: "notes", Label: "Notes", Path: "/notes/", ShapedSource: source, Auth: AuthSystem, Source: "registered", Available: true}
	pairPath := filepath.Join(home, "pairing.json")
	sessions := websession.NewStore(time.Hour, []byte("test-key-test-key-test-key-32byt"))
	h := newTestHandler(t, Options{
		RequireLogin: true, Sessions: sessions,
		Pairing: true, PairStorePath: pairPath, Panels: []Panel{panel}, Shape: opts,
	})
	alice := pairedPrincipal(t, h, newPairStore(pairPath), "alice")
	const peer = "192.0.2.20:5555"

	setupGate := shape.GateFunc(func(candidate, _, _ string) (shape.EvidenceRef, error) {
		return shape.EvidenceRef{Verdict: "pass", EvidenceID: "ev-" + candidate[:8]}, nil
	})
	activate := func(rev, req string) {
		t.Helper()
		if _, err := src.Activate(home, "notes", rev, "device:alice", src.ActivateOptions{Gate: setupGate, Request: req,
			Accepted: &shape.DatabaseAcceptance{Rev: rev, Files: []string{"supabase/migrations/20270101_notes.sql"}, By: "alice"}}); err != nil {
			t.Fatalf("activate %s: %v", req, err)
		}
	}
	activate(vMig, "Add notes migration")

	post := func(path, body string, wantCode int) string {
		t.Helper()
		hdr := alice.Clone()
		if body != "" {
			hdr.Set("Content-Type", "application/json")
		}
		w := send(h, http.MethodPost, path, peer, hdr, body)
		if w.Code != wantCode {
			t.Fatalf("POST %s = %d (want %d): %s", path, w.Code, wantCode, w.Body.String())
		}
		return w.Body.String()
	}
	readState := func() shape.State {
		t.Helper()
		st, err := shape.OpenAt(home, "notes", "device:alice")
		if err != nil {
			t.Fatal(err)
		}
		v, err := st.Read()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	hBefore, err := src.History(home, "notes", "device:alice")
	if err != nil {
		t.Fatal(err)
	}

	// Console undo across vMig must return 409, name the change & forward repair, and change nothing.
	body := post("/api/shape/notes/history/undo", "", http.StatusConflict)
	if !strings.Contains(body, "Add notes migration") || !strings.Contains(body, "supabase/migrations/20270101_notes.sql") || !strings.Contains(body, "forward") {
		t.Fatalf("console undo refusal = %q", body)
	}
	if st := readState(); st.ActiveRevision != vMig || st.LastKnownGood != base {
		t.Fatalf("state changed on console undo refusal: %+v", st)
	}
	if hAfter, err := src.History(home, "notes", "device:alice"); err != nil || hAfter.Tip != hBefore.Tip {
		t.Fatalf("history tip changed on console undo refusal: before=%s after=%s err=%v", hBefore.Tip, hAfter.Tip, err)
	}

	// Console restore to base across vMig must return 409 and change nothing.
	body = post("/api/shape/notes/history/restore", `{"rev":`+jsonQuote(base)+`}`, http.StatusConflict)
	if !strings.Contains(body, "Add notes migration") {
		t.Fatalf("console restore refusal = %q", body)
	}
	if st := readState(); st.ActiveRevision != vMig {
		t.Fatalf("state changed on console restore refusal: %+v", st)
	}

	// Activate vUI (no migration change) on top of vMig, then undo in console works.
	activate(vUI, "Update title")
	post("/api/shape/notes/history/undo", "", http.StatusOK)
	if st := readState(); st.ActiveRevision != vMig {
		t.Fatalf("after non-DB console undo: active=%s, want %s", st.ActiveRevision, vMig)
	}
}

func TestConsoleDatabaseChangeMarkAndAccept(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	work := filepath.Join(t.TempDir(), "work")
	if err := copyTree(filepath.Join(notesFixture, "app"), work); err != nil {
		t.Fatal(err)
	}
	r, err := gogit.PlainInit(work, false)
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
	baseHash, err := wt.Commit("notes: base", &gogit.CommitOptions{Author: &object.Signature{
		Name: "history-fixture", Email: "history@example.test", When: time.Now(),
	}})
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(home, "src", "local", "notes")
	if _, err := gogit.PlainClone(source, false, &gogit.CloneOptions{URL: work}); err != nil {
		t.Fatal(err)
	}
	sr, err := gogit.PlainOpen(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := sr.Storer.SetReference(plumbing.NewHashReference("refs/heads/pristine", baseHash)); err != nil {
		t.Fatal(err)
	}

	opts := productionShapeOptions()
	opts.Home, opts.WorkRoot, opts.Runner = home, filepath.Join(t.TempDir(), "shape-work"), shapedFixtureRunner(t)
	opts.Verifier = productionVerifier{home: home, runner: shapeverify.TrustedRunner{Bin: shapedFixtureRunner(t)[0], Effects: []string{"read"}}}
	opts.Activator.(*productionActivator).home = home
	panel := Panel{Name: "notes", Label: "Notes", Path: "/notes/", ShapedSource: source, Auth: AuthSystem, Source: "registered", Available: true}
	pairPath := filepath.Join(home, "pairing.json")
	sessions := websession.NewStore(time.Hour, []byte("test-key-test-key-test-key-32byt"))
	h := newTestHandler(t, Options{
		RequireLogin: true, Sessions: sessions,
		Pairing: true, PairStorePath: pairPath, Panels: []Panel{panel}, Shape: opts,
	})
	pairs := newPairStore(pairPath)
	alice := pairedPrincipal(t, h, pairs, "alice")
	bob := pairedPrincipal(t, h, pairs, "bob")
	const peer = "192.0.2.20:5555"

	svc := shapecore.Service{
		App: shapecore.App{Name: "notes", SourceDir: source},
		Options: shapecore.Options{
			Home:      home,
			WorkRoot:  opts.WorkRoot,
			Verifier:  opts.Verifier,
			Activator: opts.Activator,
		},
	}
	ws := t.TempDir()
	if err := copyTree(filepath.Join(notesFixture, "app"), ws); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "prisma", "migrations", "20270101_init"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "prisma", "migrations", "20270101_init", "migration.sql"), []byte("create table notes (id int);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cand, err := svc.Import(t.Context(), shapecore.Caller{Principal: "device:alice", Actor: "device:alice", RepresentedUser: "device:alice"}, shapecore.Wish{Request: "Add notes migration"}, ws)
	if err != nil {
		t.Fatal(err)
	}

	// GET candidate shows database_change mark and tool hint before approval.
	w := do(h, http.MethodGet, "/api/shape/notes/candidates/"+cand.ID, peer, alice)
	if w.Code != http.StatusOK {
		t.Fatalf("GET candidate = %d: %s", w.Code, w.Body.String())
	}
	var got Candidate
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.DatabaseChange == nil || got.DatabaseChange.Notice != "changes the database, cannot be undone" ||
		!strings.Contains(got.DatabaseChange.Message, "npx prisma migrate deploy") {
		t.Fatalf("console candidate missing DB mark/tool: %+v", got.DatabaseChange)
	}

	// Approve before acceptance is refused (409).
	w = send(h, http.MethodPost, "/api/shape/notes/candidates/"+cand.ID+"/approve", peer, alice, "")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "changes the database, cannot be undone") {
		t.Fatalf("console approve before accept = %d: %s", w.Code, w.Body.String())
	}

	// Bob (another principal) cannot accept alice's candidate.
	w = send(h, http.MethodPost, "/api/shape/notes/candidates/"+cand.ID+"/accept-db", peer, bob, "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("bob accept-db = %d, want 404: %s", w.Code, w.Body.String())
	}

	// Alice accepts, then approves.
	w = send(h, http.MethodPost, "/api/shape/notes/candidates/"+cand.ID+"/accept-db", peer, alice, "")
	if w.Code != http.StatusOK {
		t.Fatalf("alice accept-db = %d: %s", w.Code, w.Body.String())
	}
	w = send(h, http.MethodPost, "/api/shape/notes/candidates/"+cand.ID+"/approve", peer, alice, "")
	if w.Code != http.StatusOK {
		t.Fatalf("alice approve after accept-db = %d: %s", w.Code, w.Body.String())
	}

	// Non-migration candidate and history still expose database_scope detection limitation.
	wsPlain := t.TempDir()
	if err := copyTree(ws, wsPlain); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsPlain, "public", "index.html"), []byte("<!doctype html><h1>Plain</h1>\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plainCand, err := svc.Import(t.Context(), shapecore.Caller{Principal: "device:alice", Actor: "device:alice", RepresentedUser: "device:alice"}, shapecore.Wish{Request: "Plain UI change"}, wsPlain)
	if err != nil {
		t.Fatal(err)
	}
	w = do(h, http.MethodGet, "/api/shape/notes/candidates/"+plainCand.ID, peer, alice)
	if w.Code != http.StatusOK {
		t.Fatalf("GET plain candidate = %d: %s", w.Code, w.Body.String())
	}
	var gotPlain Candidate
	if err := json.Unmarshal(w.Body.Bytes(), &gotPlain); err != nil {
		t.Fatal(err)
	}
	if gotPlain.DatabaseChange != nil || !strings.Contains(gotPlain.DatabaseScope, "it can miss others") {
		t.Fatalf("plain candidate database_scope = %q (change=%+v)", gotPlain.DatabaseScope, gotPlain.DatabaseChange)
	}
	w = do(h, http.MethodGet, "/api/shape/notes/history", peer, alice)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "it can miss others") {
		t.Fatalf("history missing database_scope (%d): %s", w.Code, w.Body.String())
	}
}

type repairMigrationDelegate struct{}

func (repairMigrationDelegate) Delegate(_ context.Context, req DelegateRequest) (DelegateResult, error) {
	p := filepath.Join(req.Dir, "migrations")
	if err := os.MkdirAll(p, 0o755); err != nil {
		return DelegateResult{}, err
	}
	if err := os.WriteFile(filepath.Join(p, "001_repair.sql"), []byte("create table repair_log(id int);\n"), 0o600); err != nil {
		return DelegateResult{}, err
	}
	return DelegateResult{Agent: "test:repair"}, nil
}

func TestRepairCannotActivateUnacceptedMigration(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses /bin/sh")
	}
	app, _, _, base := repairFixture(t, "fix")
	act := &fakeActivator{home: app.opts.Home}
	app.opts.Delegate = repairMigrationDelegate{}
	app.opts.Activator = act
	in := Incident{ID: "repair-db", App: "notes", Kind: IncidentAPI, Path: "api/list", BaseRev: base}
	c, _, reason, refused, _ := app.repairAttempt(context.Background(), "device:alice", in, "")
	if !refused || len(act.calls) != 0 {
		t.Fatalf("repair with migration activated or not refused: refused=%v calls=%d reason=%q", refused, len(act.calls), reason)
	}
	if c.DatabaseChange == nil || !strings.Contains(reason, "bashy shape accept-db") {
		t.Fatalf("repair refusal missing DatabaseChange or accept-db guidance: change=%+v reason=%q", c.DatabaseChange, reason)
	}
}
