package src_test

import (
	"errors"
	"path/filepath"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/src"
)

// A restore the boundary refuses leaves the version line where it was. An
// accepted activation that failed before the switch leaves a line that already
// names the version, so the history walk sees nothing to cross.
func TestRefusedRestoreRecordsNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	dir, _ := setupOfferingFixture(t, home)
	s525a8WriteFile(t, dir, "public/index.html", "<h1>Plants</h1>")
	base := s525a8Commit(t, dir, "baseline")
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference("refs/heads/pristine", plumbing.NewHash(base))); err != nil {
		t.Fatal(err)
	}
	s525a8WriteFile(t, dir, "schema.prisma", "model Plant { id Int @id }")
	rev := s525a8Commit(t, dir, "schema")
	if _, err := src.Activate(home, s525a8App, base, s525a8Bob, src.ActivateOptions{Gate: s525a8Gate()}); err != nil {
		t.Fatal(err)
	}
	broken := errors.New("switch failed")
	_, err = src.Activate(home, s525a8App, rev, s525a8Bob, src.ActivateOptions{
		Gate:          s525a8Gate(),
		Accepted:      &state.DatabaseAcceptance{Rev: rev, Files: []string{"schema.prisma"}},
		PreSwitchHook: func() error { return broken },
	})
	if !errors.Is(err, broken) {
		t.Fatalf("expected the interrupted activation, got %v", err)
	}
	line := plumbing.ReferenceName(src.VersionLineRef(s525a8Bob))
	before, err := r.Reference(line, true)
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.OpenAt(home, s525a8App, s525a8Bob)
	if err != nil {
		t.Fatal(err)
	}
	// Restore takes only a kept version.
	st, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	st.LastKnownGood = rev
	if err := store.Write(st); err != nil {
		t.Fatal(err)
	}
	_, err = src.Restore(home, s525a8App, rev, s525a8Bob, src.RestoreOptions{Gate: s525a8Gate()})
	if !errors.Is(err, state.ErrDatabaseAcceptanceRequired) {
		t.Fatalf("expected database refusal, got %v", err)
	}
	after, err := r.Reference(line, true)
	if err != nil {
		t.Fatal(err)
	}
	if after.Hash() != before.Hash() {
		t.Fatalf("refused restore moved the version line from %s to %s", before.Hash(), after.Hash())
	}
	if st, _ = store.Read(); st.ActiveRevision != base {
		t.Fatalf("active version changed to %s", st.ActiveRevision)
	}
}

// A refused adoption records no closure for the version it did not adopt.
func TestRefusedAdoptRecordsNothing(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	dir, _ := setupOfferingFixture(t, home)
	s525a8WriteFile(t, dir, "public/index.html", "<h1>Plants</h1>")
	s525a8WriteFile(t, dir, "contract.bsh", "@effects(\"read\")\n")
	s525a8WriteFile(t, dir, "checks/smoke.bsh", "test -s public/index.html\n")
	base := s525a8Commit(t, dir, "baseline with checks")
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference("refs/heads/pristine", plumbing.NewHash(base))); err != nil {
		t.Fatal(err)
	}
	s525a8WriteFile(t, dir, "migrations/001.sql", "create table plants(id int);")
	s525a8WriteFile(t, dir, "shape.yaml", s525a8Shape("demo", "v1", s525a8Alice))
	rev := s525a8Commit(t, dir, "offer migration")
	s525a8Release(t, home, rev)
	if _, err := src.Offer(home, s525a8App, rev, s525a8Alice, src.OfferOptions{To: []string{s525a8Bob}}); err != nil {
		t.Fatal(err)
	}
	records := filepath.Join(dir, ".git", "bashy-closure", "*.json")
	before, _ := filepath.Glob(records)
	_, err = src.Adopt(home, s525a8App, "demo", s525a8Bob, src.AdoptOptions{Gate: s525a8Gate()})
	if !errors.Is(err, state.ErrDatabaseAcceptanceRequired) {
		t.Fatalf("expected database refusal, got %v", err)
	}
	if after, _ := filepath.Glob(records); len(after) != len(before) {
		t.Fatalf("refused adoption recorded a closure: %v -> %v", before, after)
	}
}
