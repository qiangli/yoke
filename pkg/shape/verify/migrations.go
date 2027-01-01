// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package verify

import (
	"fmt"
	"path"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// RecognizedMigrationFolders lists the common migration directories whose
// added or modified files are treated as database changes.
var RecognizedMigrationFolders = []string{
	"supabase/migrations/",
	"migrations/",
	"db/migrations/",
	"prisma/migrations/",
	"drizzle/",
	"alembic/versions/",
	"sql/migrations/",
}

// RecognizedMigrationFoldersSummary describes the recognized migration paths
// for user-facing messages.
const RecognizedMigrationFoldersSummary = "common migration folders only (supabase/migrations/, migrations/, db/migrations/, prisma/migrations/, drizzle/, alembic/versions/, sql/migrations/ with .sql, .ts, .js, .mjs, .cjs, .py, .go; plus schema.prisma and drizzle.config.*)"

// MigrationDetectionLimitation states the scope and limits of migration
// detection so callers always see it even when nothing was flagged.
const MigrationDetectionLimitation = "bashy looks for database changes in " + RecognizedMigrationFoldersSummary + "; it can miss others — absence of a flag does not establish absence of database changes"

var migrationExtensions = map[string]bool{
	".sql": true,
	".ts":  true,
	".js":  true,
	".mjs": true,
	".cjs": true,
	".py":  true,
	".go":  true,
}

var drizzleConfigNames = map[string]bool{
	"drizzle.config.ts":  true,
	"drizzle.config.js":  true,
	"drizzle.config.mjs": true,
	"drizzle.config.cjs": true,
}

func normalizeMigrationPath(p string) string {
	p = strings.TrimPrefix(path.Clean(strings.ReplaceAll(p, "\\", "/")), "./")
	if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return ""
	}
	return p
}

func isSchemaOrConfigFile(lower string) bool {
	base := path.Base(lower)
	return base == "schema.prisma" || drizzleConfigNames[base]
}

// IsImmutableMigrationFile reports whether repo-relative path p is an
// approved migration history file that may not be edited or deleted once
// approved. Declarative schema and config files (schema.prisma,
// drizzle.config.*) are database-affecting changes that require acceptance,
// not immutable migration history.
func IsImmutableMigrationFile(p string) bool {
	p = normalizeMigrationPath(p)
	if p == "" {
		return false
	}
	lower := strings.ToLower(p)
	if isIgnoredMigrationPath(lower) || isSchemaOrConfigFile(lower) {
		return false
	}
	for _, dir := range RecognizedMigrationFolders {
		if strings.HasPrefix(lower, dir) {
			return migrationExtensions[path.Ext(lower)]
		}
	}
	return false
}

// IsMigrationFile reports whether repo-relative path p is a recognized
// database migration or schema definition file, guarding against testdata,
// fixtures, docs, queries, generated types, markdown, and test files.
func IsMigrationFile(p string) bool {
	p = normalizeMigrationPath(p)
	if p == "" {
		return false
	}
	lower := strings.ToLower(p)
	if isIgnoredMigrationPath(lower) {
		return false
	}
	if isSchemaOrConfigFile(lower) {
		return true
	}
	for _, dir := range RecognizedMigrationFolders {
		if strings.HasPrefix(lower, dir) {
			return migrationExtensions[path.Ext(lower)]
		}
	}
	return false
}

func isIgnoredMigrationPath(lower string) bool {
	for _, seg := range strings.Split(lower, "/") {
		switch seg {
		case "testdata", "fixtures", "docs":
			return true
		}
	}
	if strings.HasSuffix(lower, ".md") || lower == "supabase/types.ts" {
		return true
	}
	if strings.HasPrefix(lower, "queries/") && strings.HasSuffix(lower, ".sql") {
		return true
	}
	base := path.Base(lower)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if strings.HasSuffix(stem, "_test") || strings.HasSuffix(stem, ".test") || strings.HasSuffix(stem, ".spec") {
		return true
	}
	return false
}

// MigrationDiff records recognized migration files changed between two trees.
type MigrationDiff struct {
	Added    []string
	Modified []string
	Deleted  []string
}

// Any reports whether any migration file was added or modified.
func (d MigrationDiff) Any() bool {
	return len(d.Added) > 0 || len(d.Modified) > 0
}

// Edited returns the sorted list of already-existing immutable migration
// files that were modified or deleted. Declarative schema/config files are
// excluded because they are legitimately updated alongside new migrations.
func (d MigrationDiff) Edited() []string {
	seen := make(map[string]bool, len(d.Modified)+len(d.Deleted))
	var out []string
	for _, p := range d.Modified {
		if IsImmutableMigrationFile(p) && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range d.Deleted {
		if IsImmutableMigrationFile(p) && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// EditedApprovedMessage returns the refusal message when a candidate edits or
// deletes an already-approved migration file.
func (d MigrationDiff) EditedApprovedMessage() string {
	edited := d.Edited()
	if len(edited) == 0 {
		return ""
	}
	return fmt.Sprintf("an already approved migration file may not be edited (%s); add a new migration file instead — database changes go forward only", strings.Join(edited, ", "))
}

// All returns the sorted list of added and modified migration files.
func (d MigrationDiff) All() []string {
	seen := make(map[string]bool, len(d.Added)+len(d.Modified))
	var out []string
	for _, p := range d.Added {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range d.Modified {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// ToolHint names the project's own migration tool for the changed files.
func (d MigrationDiff) ToolHint() string {
	for _, p := range d.All() {
		lower := strings.ToLower(p)
		switch {
		case strings.HasPrefix(lower, "supabase/migrations/"):
			return "supabase db push (or supabase migration up)"
		case strings.HasPrefix(lower, "prisma/migrations/") || path.Base(lower) == "schema.prisma":
			return "npx prisma migrate deploy"
		case strings.HasPrefix(lower, "drizzle/") || drizzleConfigNames[path.Base(lower)]:
			return "npx drizzle-kit migrate"
		case strings.HasPrefix(lower, "alembic/versions/"):
			return "alembic upgrade head"
		}
	}
	return "the project's own migration tool"
}

// DiffMigrationTrees inspects changes from baseTree to candTree and collects
// added, modified, and deleted migration files.
func DiffMigrationTrees(baseTree, candTree *object.Tree) (MigrationDiff, error) {
	changes, err := object.DiffTree(baseTree, candTree)
	if err != nil {
		return MigrationDiff{}, err
	}
	var diff MigrationDiff
	for _, ch := range changes {
		switch {
		case ch.To.Name == "":
			if IsMigrationFile(ch.From.Name) {
				diff.Deleted = append(diff.Deleted, ch.From.Name)
			}
		case ch.From.Name == "":
			if IsMigrationFile(ch.To.Name) {
				diff.Added = append(diff.Added, ch.To.Name)
			}
		default:
			if IsMigrationFile(ch.To.Name) {
				diff.Modified = append(diff.Modified, ch.To.Name)
			} else if IsMigrationFile(ch.From.Name) {
				diff.Deleted = append(diff.Deleted, ch.From.Name)
			}
		}
	}
	sort.Strings(diff.Added)
	sort.Strings(diff.Modified)
	sort.Strings(diff.Deleted)
	return diff, nil
}

// DiffMigrations compares baseSHA and candSHA in repoDir for recognized
// migration changes.
func DiffMigrations(repoDir, baseSHA, candSHA string) (MigrationDiff, error) {
	r, err := gogit.PlainOpen(repoDir)
	if err != nil {
		return MigrationDiff{}, fmt.Errorf("verify: open %s: %w", repoDir, err)
	}
	baseCommit, err := r.CommitObject(plumbing.NewHash(baseSHA))
	if err != nil {
		return MigrationDiff{}, fmt.Errorf("verify: base commit %s: %w", baseSHA, err)
	}
	candCommit, err := r.CommitObject(plumbing.NewHash(candSHA))
	if err != nil {
		return MigrationDiff{}, fmt.Errorf("verify: candidate commit %s: %w", candSHA, err)
	}
	baseTree, err := baseCommit.Tree()
	if err != nil {
		return MigrationDiff{}, fmt.Errorf("verify: base tree %s: %w", baseSHA, err)
	}
	candTree, err := candCommit.Tree()
	if err != nil {
		return MigrationDiff{}, fmt.Errorf("verify: candidate tree %s: %w", candSHA, err)
	}
	return DiffMigrationTrees(baseTree, candTree)
}
