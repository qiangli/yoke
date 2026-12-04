// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package weave

import (
	"bytes"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func TestWeaveAddFromTodoPoints(t *testing.T) {
	for _, scope := range []string{"repo", "host"} {
		for _, points := range []int{0, 1, 2, 3, 5, 8} {
			t.Run(scope+"/"+strconv.Itoa(points), func(t *testing.T) {
				root := setupIsolationFixture(t)
				t.Chdir(root)
				t.Setenv("BASHY_TODO_DIR", filepath.Join(t.TempDir(), "todo"))
				store := todopkg.RepoStore(root)
				if scope == "host" {
					var err error
					store, err = todopkg.UserStore("")
					if err != nil {
						t.Fatal(err)
					}
				}
				item, err := todopkg.Add(store, "Pointed todo", "Task body", "p1", nil, "", "")
				if err != nil {
					t.Fatal(err)
				}
				args := []string{"add", "--from-todo", item.ID, "--json"}
				if points != 0 {
					args = append(args, "--points", strconv.Itoa(points))
				}
				if out, code := runWeave(t, args...); code != 0 {
					t.Fatalf("add exit=%d: %s", code, out)
				}
				dir, err := weaveQueueDir(root)
				if err != nil {
					t.Fatal(err)
				}
				q, err := loadWeaveQueue(dir)
				if err != nil {
					t.Fatal(err)
				}
				run := findWeaveItem(q, 1)
				if run == nil {
					t.Fatal("created run missing from queue")
				}
				if run.Points != points || run.Register != item.ID {
					t.Fatalf("run points=%d register=%s, want points=%d register=%s", run.Points, run.Register, points, item.ID)
				}
				linked, err := store.Resolve(item.ID)
				if err != nil {
					t.Fatal(err)
				}
				if linked.Weave != run.ID || linked.Status != todopkg.StatusAssigned {
					t.Fatalf("todo link = %+v, want assigned to run %d", linked, run.ID)
				}
			})
		}
	}
}

func TestWeaveAddFromTodoRepoAndHost(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_TODO_DIR", filepath.Join(home, ".bashy", "todo"))

	dir := weaveTestRepo(t)
	t.Chdir(dir)

	// 1. Create a repo todo item in docs/todo
	repoStore := todopkg.RepoStore(dir)
	repoItem, err := todopkg.Add(repoStore, "Repo task item", "Repo body", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// 2. Create a host user todo item in ~/.bashy/todo/steward
	userStore, err := todopkg.UserStore("")
	if err != nil {
		t.Fatal(err)
	}
	userItem, err := todopkg.Add(userStore, "Host task item", "Host body", "p0", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// 3. Seed run from repo todo
	cmd1 := newWeaveAddCmd()
	cmd1.SetArgs([]string{"--from-todo", repoItem.ID[:8]})
	outBuf1 := &bytes.Buffer{}
	cmd1.SetOut(outBuf1)
	if err := cmd1.Execute(); err != nil {
		t.Fatalf("weave add --from-todo repo item failed: %v", err)
	}

	// Verify repo item is assigned and linked to weave #1
	repoLoaded, err := repoStore.Resolve(repoItem.ID)
	if err != nil {
		t.Fatal(err)
	}
	if repoLoaded.Status != todopkg.StatusAssigned {
		t.Fatalf("expected repo todo status assigned, got %s", repoLoaded.Status)
	}
	if repoLoaded.Weave != 1 {
		t.Fatalf("expected repo todo Weave=1, got %d", repoLoaded.Weave)
	}

	// Verify weave status 1 shows register link
	statusCmd1 := newWeaveStatusCmd()
	statusCmd1.SetArgs([]string{"1"})
	statusBuf1 := &bytes.Buffer{}
	statusCmd1.SetOut(statusBuf1)
	if err := statusCmd1.Execute(); err != nil {
		t.Fatalf("weave status 1 failed: %v", err)
	}
	if !strings.Contains(statusBuf1.String(), repoItem.ID[:8]) {
		t.Fatalf("weave status output missing register link: %s", statusBuf1.String())
	}

	// 4. Seed run from host user todo
	cmd2 := newWeaveAddCmd()
	cmd2.SetArgs([]string{"--from-todo", userItem.ID[:8]})
	outBuf2 := &bytes.Buffer{}
	cmd2.SetOut(outBuf2)
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("weave add --from-todo user item failed: %v", err)
	}

	// Verify user item is assigned and linked to weave #2
	userLoaded, err := userStore.Resolve(userItem.ID)
	if err != nil {
		t.Fatal(err)
	}
	if userLoaded.Status != todopkg.StatusAssigned {
		t.Fatalf("expected user todo status assigned, got %s", userLoaded.Status)
	}
	if userLoaded.Weave != 2 {
		t.Fatalf("expected user todo Weave=2, got %d", userLoaded.Weave)
	}

	// Verify todo show for repo todo shows weave #1 link
	todoShowCmd1 := todopkg.NewTodoCmd()
	todoShowBuf1 := &bytes.Buffer{}
	todoShowCmd1.SetOut(todoShowBuf1)
	todoShowCmd1.SetArgs([]string{"--repo", "show", repoItem.ID[:8]})
	if err := todoShowCmd1.Execute(); err != nil {
		t.Fatalf("todo show failed: %v", err)
	}
	if !strings.Contains(todoShowBuf1.String(), "weave     #1") {
		t.Fatalf("todo show output missing weave #1 link: %s", todoShowBuf1.String())
	}

	// 5. Test merge reconciliation: weaveCloseRegisterOnMerge
	root, workspace, sha := setupMergeFixture(t)
	repoStoreMerge := todopkg.RepoStore(root)
	mItem, err := todopkg.Add(repoStoreMerge, "Merge task", "Merge body", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	mItem.Status = todopkg.StatusAssigned
	mItem.Weave = 10
	if _, err := repoStoreMerge.Save(mItem); err != nil {
		t.Fatal(err)
	}

	gitT(t, root, "fetch", "-q", workspace, "agent/weave-issue-1:agent/weave-issue-1")
	gitT(t, root, "merge", "-q", "--no-ff", "-m", "merge issue 1", "agent/weave-issue-1")

	runItem := &weaveItem{ID: 10, Register: mItem.ID, Owner: "agent", State: "done", Head: sha, Workspace: workspace, CommitsAhead: 1}
	weaveCloseRegisterOnMerge(root, "main", runItem)

	mLoaded, err := repoStoreMerge.Resolve(mItem.ID)
	if err != nil {
		t.Fatal(err)
	}
	if mLoaded.Status != todopkg.StatusDone {
		t.Fatalf("expected merged todo status to be done, got %s", mLoaded.Status)
	}
	if mLoaded.Closed == nil {
		t.Fatal("expected Closed timestamp to be set")
	}
	if mLoaded.Weave != 10 {
		t.Fatalf("expected Weave=10 to be retained on merged todo, got %d", mLoaded.Weave)
	}

	// 6. Test abandon reconciliation: weaveReleaseRegister
	abItem, err := todopkg.Add(repoStoreMerge, "Abandon task", "Abandon body", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	abItem.Status = todopkg.StatusAssigned
	abItem.Weave = 11
	if _, err := repoStoreMerge.Save(abItem); err != nil {
		t.Fatal(err)
	}

	abRun := &weaveItem{ID: 11, Register: abItem.ID}
	weaveReleaseRegister(root, abRun)

	abLoaded, err := repoStoreMerge.Resolve(abItem.ID)
	if err != nil {
		t.Fatal(err)
	}
	if abLoaded.Status != todopkg.StatusTodo {
		t.Fatalf("expected abandoned todo status to revert to todo, got %s", abLoaded.Status)
	}
	if abLoaded.Weave != 0 {
		t.Fatalf("expected abandoned todo Weave link to be cleared (0), got %d", abLoaded.Weave)
	}
}

// TestWeaveAddFromTodoBodyAndVerifyOverrides pins the sprint-743 finding:
// `weave add --from-todo ID --body B --verify V` used to create a run whose
// body was the todo note and that carried no verify command. An explicit
// --body now replaces the note (flag PRESENCE decides, so `--body ""` drops
// the note), the linked refs are appended after that selection, and
// --verify lands on the run.
func TestWeaveAddFromTodoBodyAndVerifyOverrides(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		refs     []string
		wantBody string
		wantNote bool
		wantVfy  string
	}{
		{name: "absent body keeps the todo note", wantNote: true},
		{name: "explicitly empty body drops the note", args: []string{"--body", ""}, wantNote: false},
		{name: "nonempty body replaces the note", args: []string{"--body", "explicit body"}, wantBody: "explicit body", wantNote: false},
		{
			name:     "verify plus linked refs",
			args:     []string{"--body", "explicit body", "--verify", "go test ./..."},
			refs:     []string{"../sh", "coreutils"},
			wantBody: "explicit body",
			wantNote: false,
			wantVfy:  "go test ./...",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := setupIsolationFixture(t)
			t.Chdir(root)
			t.Setenv("BASHY_TODO_DIR", filepath.Join(t.TempDir(), "todo"))
			store := todopkg.RepoStore(root)
			item, err := todopkg.AddWith(store, "Override todo", "todo note", "p2", nil, "", "", func(it *issue.Issue) {
				it.Refs = tc.refs
			})
			if err != nil {
				t.Fatal(err)
			}
			args := append([]string{"add", "--from-todo", item.ID, "--json"}, tc.args...)
			if out, code := runWeave(t, args...); code != 0 {
				t.Fatalf("add exit=%d: %s", code, out)
			}
			dir, err := weaveQueueDir(root)
			if err != nil {
				t.Fatal(err)
			}
			q, err := loadWeaveQueue(dir)
			if err != nil {
				t.Fatal(err)
			}
			run := findWeaveItem(q, 1)
			if run == nil {
				t.Fatal("created run missing from queue")
			}
			if got := strings.Contains(run.Body, "todo note"); got != tc.wantNote {
				t.Fatalf("body = %q, want todo note present=%v", run.Body, tc.wantNote)
			}
			if tc.wantBody != "" && !strings.HasPrefix(run.Body, tc.wantBody) {
				t.Fatalf("body = %q, want it to start with %q", run.Body, tc.wantBody)
			}
			if tc.wantBody == "" && !tc.wantNote && run.Body != "" {
				t.Fatalf("explicitly empty body with no refs should stay empty, got %q", run.Body)
			}
			for _, ref := range tc.refs {
				if !strings.Contains(run.Body, ref) {
					t.Fatalf("body = %q, want linked ref %q appended after the explicit body", run.Body, ref)
				}
			}
			if run.VerifyCommand != tc.wantVfy {
				t.Fatalf("verify_command = %q, want %q", run.VerifyCommand, tc.wantVfy)
			}
			if run.Priority != "p2" || run.Register != item.ID {
				t.Fatalf("priority=%q register=%q, want seeded p2 / %s", run.Priority, run.Register, item.ID)
			}
		})
	}
}
