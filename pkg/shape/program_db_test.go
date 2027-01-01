package shape

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A host program's candidate reaches the version pointer through
// activateProgram: refused without the person's acceptance, and activated
// with it only because the acceptance is handed down to the boundary.
func TestProgramDatabaseChangeNeedsAcceptance(t *testing.T) {
	s, c, input := programFixture(t)
	ctx := context.Background()
	if e := os.MkdirAll(filepath.Join(input, "migrations"), 0o700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(input, "migrations", "001.sql"), []byte("create table a(id int);\n"), 0o600); e != nil {
		t.Fatal(e)
	}
	candidate, e := s.Import(ctx, c, Wish{Request: "add a table"}, input)
	if e != nil {
		t.Fatal(e)
	}
	base, _ := s.active(c.Principal)
	if _, e = s.Approve(ctx, c, candidate.ID); !errors.Is(e, ErrDatabaseAcceptanceRequired) {
		t.Fatalf("program database change approved without acceptance: %v", e)
	}
	if now, _ := s.active(c.Principal); now != base {
		t.Fatalf("refused approval moved the version in use: %s -> %s", base, now)
	}
	if _, e = s.AcceptDatabaseChange(ctx, c, candidate.ID); e != nil {
		t.Fatal(e)
	}
	approved, e := s.Approve(ctx, c, candidate.ID)
	if e != nil {
		t.Fatalf("accepted program database change refused: %v", e)
	}
	if now, _ := s.active(c.Principal); now != approved.Rev {
		t.Fatalf("active = %s, want %s", now, approved.Rev)
	}
}
