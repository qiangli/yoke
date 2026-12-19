package src_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src"
)

func TestUndoLastMergedPR(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		two, divergent, manual bool
	}{
		{name: "one multi-commit proposal"},
		{name: "two consecutive proposals", two: true},
		{name: "three-way merge", two: true, divergent: true},
		{name: "manual commit after proposal", manual: true},
		{name: "manual commit between proposals", two: true, manual: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			_, pristine := seedFixture(t, home)
			fetchAt(t, home, pristine)
			reviewWaiver(t, home)
			dir := destOf(home)
			t.Setenv("BASHY_AGENT", "operator")
			r, err := gogit.PlainOpen(dir)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := r.Config()
			if err != nil {
				t.Fatal(err)
			}
			cfg.User.Name = m2AuthorName
			cfg.User.Email = m2AuthorEmail
			if err := r.SetConfig(cfg); err != nil {
				t.Fatal(err)
			}
			commit := func(sha string) *object.Commit {
				t.Helper()
				c, err := r.CommitObject(plumbing.NewHash(sha))
				if err != nil {
					t.Fatal(err)
				}
				return c
			}
			open := func(name string) src.PR {
				t.Helper()
				if err := src.CreateBranch(home, "yoke", name); err != nil {
					t.Fatal(err)
				}
				path := "pkg/weave/" + name + "/new.txt"
				writeWork(t, dir, path, "initial")
				commitWork(t, dir, "start "+name)
				writeWork(t, dir, path, "final")
				commitWork(t, dir, "finish "+name)
				p, err := src.OpenPR(home, "yoke", name, name, "")
				if err != nil {
					t.Fatal(err)
				}
				return p
			}
			merge := func(p src.PR) src.PR {
				t.Helper()
				p, err := src.MergePR(home, p.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: "local"}); err != nil {
					t.Fatal(err)
				}
				return p
			}
			undo := func(p src.PR, repo, actor, before string) {
				t.Helper()
				tip := resolve(t, dir, "local")
				got, err := src.UndoLastMergedPR(home, repo, actor)
				if err != nil {
					t.Fatal(err)
				}
				saved, err := src.GetPR(home, p.ID)
				if err != nil {
					t.Fatal(err)
				}
				if actor == "" {
					actor = "operator"
				}
				if !reflect.DeepEqual(saved, got) || saved.State != "undone" || saved.UndoneBy != actor || saved.UndoSHA != resolve(t, dir, "local") {
					t.Fatalf("unexpected undo record %+v", saved)
				}
				if _, err := time.Parse(time.RFC3339, saved.UndoneAt); err != nil {
					t.Fatal(err)
				}
				c := commit(saved.UndoSHA)
				if c.NumParents() != 1 || c.ParentHashes[0].String() != tip || c.TreeHash != commit(before).TreeHash || c.Message != "Undo PR "+p.ID+": "+p.Title+"\n" {
					t.Fatalf("unexpected undo commit %v", c)
				}
				if _, err := os.Stat(filepath.Join(dir, "pkg/weave", p.Head)); !os.IsNotExist(err) {
					t.Fatalf("proposal directory still present: %v", err)
				}
				if resolve(t, dir, "pristine") != pristine {
					t.Fatal("pristine moved")
				}
			}

			var second src.PR
			if tc.divergent {
				second = open("second")
			}
			first := merge(open("first"))
			var manual string
			if tc.manual {
				writeWork(t, dir, "manual.txt", "keep")
				manual = commitWork(t, dir, "keep manual edit")
			}
			if tc.two {
				before := resolve(t, dir, "local")
				if !tc.divergent {
					second = open("second")
				}
				second = merge(second)
				if tc.divergent && commit(second.MergedSHA).NumParents() != 2 {
					t.Fatal("expected a merge commit")
				}
				undo(second, "yoke", "", before)
				if readWork(t, dir, "pkg/weave/first/new.txt") != "final" {
					t.Fatal("earlier proposal lost")
				}
			}
			if tc.manual {
				tip := resolve(t, dir, "local")
				_, err := src.UndoLastMergedPR(home, "yoke", "alice")
				if err == nil || !strings.Contains(err.Error(), manual[:12]+" keep manual edit") || !strings.Contains(err.Error(), "bashy src log yoke") || !strings.Contains(err.Error(), "bashy src revert yoke") || strings.Contains(err.Error(), "--apply") {
					t.Fatalf("missing or destructive refusal details: %v", err)
				}
				saved, err := src.GetPR(home, first.ID)
				if err != nil || !reflect.DeepEqual(saved, first) || resolve(t, dir, "local") != tip || readWork(t, dir, "manual.txt") != "keep" {
					t.Fatalf("refusal changed local or PR: %+v %v", saved, err)
				}
				return
			}
			undo(first, "github.com/qiangli/yoke", "alice", pristine)
			_, err = src.UndoLastMergedPR(home, "yoke", "alice")
			if !errors.Is(err, src.ErrNothingToUndo) || !strings.Contains(err.Error(), "bashy shape wish src/yoke REQUEST") || !strings.Contains(err.Error(), "bashy src status yoke") {
				t.Fatalf("expected nothing to undo with guidance: %v", err)
			}
		})
	}
}
