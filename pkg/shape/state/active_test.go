// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package state

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// dbRepo commits one tree per step and returns the revisions by name.
func dbRepo(t *testing.T) (string, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	r, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, _ := r.Worktree()
	revs := map[string]string{}
	step := func(name, path, body string) {
		t.Helper()
		full := filepath.Join(dir, path)
		if body == "" {
			err = os.Remove(full)
		} else if err = os.MkdirAll(filepath.Dir(full), 0o700); err == nil {
			err = os.WriteFile(full, []byte(body), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err = wt.Add(path); err != nil {
			t.Fatal(err)
		}
		h, err := wt.Commit(name, &gogit.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@example.test", When: time.Unix(1, 0)}})
		if err != nil {
			t.Fatal(err)
		}
		revs[name] = h.String()
	}
	step("base", "index.html", "<h1>a</h1>")
	step("page", "index.html", "<h1>b</h1>")
	step("schema", "schema.prisma", "model A { id Int @id }")
	step("noschema", "schema.prisma", "")
	step("migration", "migrations/001.sql", "create table a(id int);")
	step("edited", "migrations/001.sql", "create table b(id int);")
	return dir, revs
}

func TestSetActiveIsTheDatabaseBoundary(t *testing.T) {
	dir, rev := dbRepo(t)
	accept := func(name string, files ...string) *DatabaseAcceptance {
		return &DatabaseAcceptance{Rev: rev[name], Files: files, By: "alice"}
	}
	for _, tc := range []struct {
		name     string
		old, new string // step names; "" is no version
		rec      Switch
		want     error
	}{
		{"fresh install needs no repo", "", "schema", Switch{}, nil},
		{"first change of a running release", "", "schema", Switch{Repo: dir, Base: rev["base"]}, ErrDatabaseAcceptanceRequired},
		{"ordinary change", "base", "page", Switch{Repo: dir}, nil},
		{"added schema, nobody accepted", "page", "schema", Switch{Repo: dir}, ErrDatabaseAcceptanceRequired},
		{"acceptance of another version", "page", "schema", Switch{Repo: dir, Accepted: accept("migration", "schema.prisma")}, ErrDatabaseAcceptanceRequired},
		{"acceptance that names other files", "page", "schema", Switch{Repo: dir, Accepted: accept("schema", "migrations/001.sql")}, ErrDatabaseAcceptanceRequired},
		{"the person's acceptance", "page", "schema", Switch{Repo: dir, Accepted: accept("schema", "schema.prisma")}, nil},
		{"deleted schema, nobody accepted", "schema", "noschema", Switch{Repo: dir}, ErrDatabaseAcceptanceRequired},
		{"deleted schema, accepted", "schema", "noschema", Switch{Repo: dir, Accepted: accept("noschema", "schema.prisma")}, nil},
		{"going back across a database change", "schema", "page", Switch{Repo: dir}, ErrDatabaseAcceptanceRequired},
		{"edited approved migration, even accepted", "migration", "edited", Switch{Repo: dir, Accepted: accept("edited", "migrations/001.sql")}, ErrApprovedMigrationEdited},
		{"retiring an app with a schema", "schema", "", Switch{Repo: dir}, ErrDatabaseAcceptanceRequired},
		{"retiring an app without one", "page", "", Switch{Repo: dir}, nil},
		{"same version", "schema", "schema", Switch{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := OpenAt(t.TempDir(), "app", "device:alice")
			if err != nil {
				t.Fatal(err)
			}
			if tc.old != "" {
				if err := s.SetActive(State{}, rev[tc.old], Switch{}); err != nil {
					t.Fatal(err)
				}
			}
			err = s.SetActive(State{LastKnownGood: "x"}, rev[tc.new], tc.rec)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("SetActive = %v, want %v", err, tc.want)
			}
			got, _ := s.Read()
			want := rev[tc.new]
			if tc.want != nil {
				want = rev[tc.old]
			}
			if got.ActiveRevision != want || (tc.want != nil && got.LastKnownGood != "") {
				t.Fatalf("state after = %+v, want active %q and nothing written on refusal", got, want)
			}
		})
	}

	s, _ := OpenAt(t.TempDir(), "app", "device:alice")
	if err := s.SetActive(State{}, rev["page"], Switch{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(State{ActiveRevision: rev["schema"]}); !errors.Is(err, ErrActiveMoved) {
		t.Fatalf("Write moved the version in use: %v", err)
	}
	if err := s.Write(State{ActiveRevision: rev["page"], LastKnownGood: "x"}); err != nil {
		t.Fatalf("Write of an unchanged version: %v", err)
	}
	if err := s.SetActive(State{}, rev["schema"], Switch{Repo: t.TempDir()}); err == nil {
		t.Fatal("SetActive passed a change it could not compare")
	}
}

// Every function that calls SetActive, mints an acceptance or hands one on,
// with the test that shows its database case. A site that is not listed here
// fails the walk below: add its case first.
var boundarySites = map[string]string{
	"pkg/src/activate.go:activateUnlocked":         "pkg/src:TestReviewAdoptMigrationNeedsAcceptance",
	"pkg/src/history.go:restoreUnlocked":           "pkg/src:TestForwardOnlyUndoAndRestore",
	"pkg/src/genie_app.go:undoGenieApp":            "pkg/shape/state:TestSetActiveIsTheDatabaseBoundary", // "retiring an app with a schema"
	"pkg/shape/db_forward.go:AcceptDatabaseChange": "pkg/shape:TestDatabaseChangeRequiresAcceptancePerChange",
	"pkg/shape/production.go:Activate":             "pkg/shape:TestReviewDeletingSchemaNeedsAcceptance",
	"pkg/shape/service.go:approve":                 "pkg/shape:TestDatabaseChangeRequiresAcceptancePerChange",
	"pkg/shape/program_runtime.go:activateProgram": "pkg/shape:TestProgramDatabaseChangeNeedsAcceptance",
}

func TestEveryCallerOfSetActiveHasACase(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	words := [][]byte{[]byte("SetActive"), []byte("DatabaseAcceptance"), []byte("Accepted:")}
	found := map[string]bool{}
	tests := map[string]bool{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == "testdata" || n == "node_modules" || n == "vendor" || (strings.HasPrefix(n, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(path, "_test.go") {
			for _, want := range boundarySites {
				pkg, name, _ := strings.Cut(want, ":")
				if filepath.ToSlash(filepath.Dir(rel)) == pkg && bytes.Contains(b, []byte("func "+name+"(")) {
					tests[want] = true
				}
			}
			return nil
		}
		if !slices.ContainsFunc(words, func(w []byte) bool { return bytes.Contains(b, w) }) {
			return nil
		}
		f, err := parser.ParseFile(fset, path, b, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "SetActive" {
						found[rel+":"+fn.Name.Name] = true
					}
				case *ast.CompositeLit:
					typ := typeName(x.Type)
					if typ == "DatabaseAcceptance" {
						found[rel+":"+fn.Name.Name] = true
					}
					for _, el := range x.Elts {
						kv, ok := el.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						key, _ := kv.Key.(*ast.Ident)
						if key == nil {
							continue
						}
						if key.Name == "DatabaseAcceptance" || (key.Name == "Accepted" && (typ == "Switch" || typ == "ActivateOptions")) {
							found[rel+":"+fn.Name.Name] = true
						}
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for site := range found {
		if boundarySites[site] == "" {
			t.Errorf("%s moves the version in use or handles a database acceptance without a case in boundarySites", site)
		}
	}
	for site, test := range boundarySites {
		if !found[site] {
			t.Errorf("%s is listed but no longer reaches the boundary; remove it", site)
		}
		if !tests[test] {
			t.Errorf("%s: its case %s does not exist", site, test)
		}
	}
}

func typeName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.StarExpr:
		return typeName(x.X)
	}
	return ""
}
