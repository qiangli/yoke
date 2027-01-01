// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package verify

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestMigrationRecognitionAndGuards(t *testing.T) {
	recognized := []string{
		"supabase/migrations/20270101_init.sql",
		"migrations/001_create_users.up.sql",
		"migrations/001_create_users.down.sql",
		"db/migrations/20270101_add_posts.ts",
		"prisma/migrations/20270101_init/migration.sql",
		"drizzle/0000_initial.sql",
		"alembic/versions/abc123_init.py",
		"sql/migrations/001.sql",
		"schema.prisma",
		"prisma/schema.prisma",
		"drizzle.config.ts",
		"drizzle.config.js",
	}
	for _, p := range recognized {
		if !IsMigrationFile(p) {
			t.Errorf("IsMigrationFile(%q) = false, want true", p)
		}
	}

	ignored := []string{
		"public/index.html",
		"src/App.tsx",
		"queries/list_users.sql",
		"testdata/migrations/001.sql",
		"fixtures/migrations/001.sql",
		"docs/migrations/notes.md",
		"migrations/README.md",
		"migrations/001_test.go",
		"migrations/001.test.ts",
		"supabase/types.ts",
		"db/seed.ts",
	}
	for _, p := range ignored {
		if IsMigrationFile(p) {
			t.Errorf("IsMigrationFile(%q) = true, want false", p)
		}
	}

	dir := t.TempDir()
	r, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(rel); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(msg string) string {
		t.Helper()
		h, err := wt.Commit(msg, &gogit.CommitOptions{
			Author: &object.Signature{Name: "tester", Email: "tester@example.invalid", When: time.Now()},
		})
		if err != nil {
			t.Fatal(err)
		}
		return h.String()
	}

	write("supabase/migrations/001_init.sql", "create table users (id int);\n")
	write("public/index.html", "<h1>v0</h1>\n")
	base := commit("base with migration")

	// Editing UI and adding ignored files must leave DiffMigrations empty.
	write("public/index.html", "<h1>v1</h1>\n")
	write("queries/users.sql", "select * from users;\n")
	write("supabase/types.ts", "export type User = { id: number };\n")
	write("docs/schema.md", "# Schema\n")
	write("testdata/migrations/002.sql", "create table ignored (id int);\n")
	uiOnly := commit("ui and non-migration files")

	diffUI, err := DiffMigrations(dir, base, uiOnly)
	if err != nil {
		t.Fatal(err)
	}
	if diffUI.Any() || len(diffUI.All()) != 0 {
		t.Fatalf("UI + ignored files reported migration diff: %+v", diffUI)
	}

	// Adding and modifying migration files must be detected.
	write("prisma/migrations/20270102_posts/migration.sql", "create table posts (id int);\n")
	write("supabase/migrations/001_init.sql", "create table users (id int, name text);\n")
	withMig := commit("add and modify migrations")

	diffMig, err := DiffMigrations(dir, uiOnly, withMig)
	if err != nil {
		t.Fatal(err)
	}
	wantAdded := []string{"prisma/migrations/20270102_posts/migration.sql"}
	wantMod := []string{"supabase/migrations/001_init.sql"}
	if !slices.Equal(diffMig.Added, wantAdded) || !slices.Equal(diffMig.Modified, wantMod) {
		t.Fatalf("DiffMigrations = %+v, want added=%v modified=%v", diffMig, wantAdded, wantMod)
	}
}

func TestApprovedMigrationFileMayNotBeEdited(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	r, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := wt.Add(rel); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(msg string) string {
		t.Helper()
		h, err := wt.Commit(msg, &gogit.CommitOptions{
			Author: &object.Signature{Name: "tester", Email: "tester@example.invalid", When: time.Now()},
		})
		if err != nil {
			t.Fatal(err)
		}
		return h.String()
	}

	write("contract.bsh", "@effects(\"read\")\n")
	write("checks/smoke.bsh", "test -s public/index.html\n")
	write("public/index.html", "<h1>app</h1>\n")
	write("migrations/001_init.sql", "create table users (id int);\n")
	write("prisma/schema.prisma", "model User { id Int @id }\n")
	write("drizzle.config.ts", "export default { out: './drizzle' }\n")
	base := commit("approved baseline with 001_init.sql")

	// Adding a NEW migration file alongside updating mutable schema/config passes verification checks.
	write("migrations/002_posts.sql", "create table posts (id int);\n")
	write("prisma/schema.prisma", "model User { id Int @id }\nmodel Post { id Int @id }\n")
	write("drizzle.config.ts", "export default { out: './drizzle', strict: true }\n")
	added := commit("add 002_posts.sql and update mutable schema/config")

	// Editing an already-approved migration file must fail verification.
	write("migrations/001_init.sql", "create table users (id bigint);\n")
	edited := commit("edit 001_init.sql")

	runner := TrustedRunner{Bin: "/bin/sh", Effects: []string{"read"}}
	repAdded, err := Run(t.Context(), Options{
		Home: home, RepoDir: dir, BaseSHA: base, CandidateSHA: added, Principal: "alice", Runner: runner,
	})
	if err != nil || !repAdded.Passed() {
		t.Fatalf("adding new migration + schema/config update failed verify: %v %+v", err, repAdded.Record)
	}

	repEdited, err := Run(t.Context(), Options{
		Home: home, RepoDir: dir, BaseSHA: added, CandidateSHA: edited, Principal: "alice", Runner: runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if repEdited.Passed() || !strings.Contains(repEdited.Record.Reason, "already approved migration file may not be edited") ||
		!strings.Contains(repEdited.Record.Reason, "migrations/001_init.sql") {
		t.Fatalf("editing approved migration passed or wrong reason: %+v", repEdited.Record)
	}

	if !strings.Contains(MigrationDetectionLimitation, "common migration folders only") ||
		!strings.Contains(MigrationDetectionLimitation, "it can miss others") ||
		!strings.Contains(MigrationDetectionLimitation, "absence of a flag does not establish absence of database changes") {
		t.Fatalf("MigrationDetectionLimitation = %q", MigrationDetectionLimitation)
	}
}
