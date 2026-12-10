// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package todo

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/issue"
)

// isolatedHome is the starter-gate venue: HOME and BASHY_HOME are separate
// temp dirs (BASHY_HOME is NOT $HOME/.bashy), the cwd is not a git repo, and
// BASHY_TODO_DIR is unset.
func isolatedHome(t *testing.T) (home, bashyHome string) {
	t.Helper()
	home, bashyHome = t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", bashyHome)
	t.Setenv("BASHY_TODO_DIR", "")
	t.Chdir(t.TempDir())
	if _, ok := FindGitRoot(); ok {
		t.Skip("temp dir is inside a git repo; the non-repo venue cannot be built here")
	}
	return home, bashyHome
}

func runTodo(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := NewTodoCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

// c59ddf1f: the personal host list lives under $BASHY_HOME/todo, like every
// other bashy store, so a sandboxed BASHY_HOME never writes the user's list.
func TestHostStoreHonoursBashyHome(t *testing.T) {
	home, bashyHome := isolatedHome(t)
	root, err := Root()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(bashyHome, "todo"); root != want {
		t.Fatalf("Root() = %s, want %s (BASHY_HOME ignored)", root, want)
	}
	if out, err := runTodo(t, "add", "seed", "--no-sprint"); err != nil {
		t.Fatalf("todo add: %v\n%s", err, out)
	}
	hits, _ := filepath.Glob(filepath.Join(bashyHome, "todo", DefaultOwner, "*-seed.md"))
	if len(hits) != 1 {
		t.Fatalf("todo add wrote %d files under $BASHY_HOME/todo/%s, want 1", len(hits), DefaultOwner)
	}
	if _, err := os.Stat(filepath.Join(home, ".bashy", "todo")); !os.IsNotExist(err) {
		t.Fatalf("todo add wrote into $HOME/.bashy/todo despite BASHY_HOME (stat err=%v)", err)
	}
	out, err := runTodo(t, "show", strings.TrimSuffix(filepath.Base(hits[0])[:12], "-"))
	if err != nil || !strings.Contains(out, "seed") {
		t.Fatalf("todo show after add: %v\n%s", err, out)
	}
}

// BASHY_TODO_DIR still wins over BASHY_HOME.
func TestHostStoreTodoDirOverridesBashyHome(t *testing.T) {
	_, _ = isolatedHome(t)
	dir := t.TempDir()
	t.Setenv("BASHY_TODO_DIR", dir)
	if root, err := Root(); err != nil || root != dir {
		t.Fatalf("Root() = %q, %v; want %s", root, err, dir)
	}
}

// 29c01704: the starter-gate team-triage shape — a visitor feedback item
// (fb-<hex> id) filed through issue.File into the app store under an isolated
// BASHY_HOME, then read back with `todo --app APP show ID --json` from a
// non-repo cwd.
func TestAppShowFeedbackItemUnderBashyHome(t *testing.T) {
	_, bashyHome := isolatedHome(t)
	filed, err := issue.File(context.Background(), AppStore(bashyHome, "starter"), issue.Issue{
		Source: "site", Kind: issue.KindFeature, Text: "please add opening hours",
		Reporter: "visitor", Tier: "visitor", Ref: "req-1", App: "starter",
	})
	if filed.ID == "" {
		t.Fatalf("issue.File: %v", err)
	}
	if !strings.HasPrefix(filed.ID, "fb-") {
		t.Fatalf("filed id %q, want an fb- id", filed.ID)
	}
	out, err := runTodo(t, "--app", "starter", "show", filed.ID, "--json")
	if err != nil {
		t.Fatalf("todo --app starter show %s: %v\n%s", filed.ID, err, out)
	}
	var node struct{ ID, Title string }
	if err := json.Unmarshal([]byte(out), &node); err != nil || node.ID != filed.ID {
		t.Fatalf("show --json = %q (err %v), want id %s", out, err, filed.ID)
	}
}
