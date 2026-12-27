package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNestedResetPreservesWork(t *testing.T) {
	for _, kind := range []string{"clone", "linked", "submodule"} {
		for _, args := range [][]string{{"reset", "--hard", "HEAD~1"}, {"reset", "--hard", "origin/main"}, {"read-tree", "--reset", "-u", "HEAD~1"}} {
			t.Run(kind+"/"+strings.Join(args, " "), func(t *testing.T) {
				for _, native := range []bool{false, true} {
					d := initSimpleRepo(t, map[string]string{"a": "a"})
					hostGit(t, d, "update-ref", "refs/remotes/origin/main", "HEAD")
					switch kind {
					case "clone":
						hostGit(t, d, "clone", "-q", ".", "sub")
					case "linked":
						hostGit(t, d, "worktree", "add", "--detach", "sub")
					case "submodule":
						hostGit(t, d, "-c", "protocol.file.allow=always", "submodule", "add", "-q", "./", "sub")
					}
					write(t, d, "sub/work", "unsaved")
					hostGit(t, d, "add", "-A")
					hostGit(t, d, "-c", "user.name=T", "-c", "user.email=t@t", "commit", "-qm", "nested")
					if native {
						r, e := Exec(context.Background(), d, args)
						if e != nil || r.ExitCode != 0 {
							t.Fatalf("%+v %v", r, e)
						}
					} else {
						hostGit(t, d, args...)
					}
					if b, e := os.ReadFile(filepath.Join(d, "sub/work")); string(b) != "unsaved" || e != nil {
						t.Fatalf("native=%v lost work: %v", native, e)
					}
					if s := hostGit(t, d, "ls-files", "sub"); s != "" {
						t.Fatalf("still indexed: %s", s)
					}
				}
			})
		}
	}
}

func TestNestedLegacyTracked(t *testing.T) {
	d := initSimpleRepo(t, map[string]string{"a": "a", "sub/a": "a"})
	hostGit(t, d, "-C", "sub", "init", "-q")
	write(t, d, "a", "edited")
	want := hostGit(t, d, "status", "--porcelain")
	r, e := Exec(context.Background(), d, []string{"status", "--porcelain"})
	if e == nil && r.ExitCode == 0 && r.Stdout != want {
		t.Errorf("status %q want %q", r.Stdout, want)
	}
	r, e = Exec(context.Background(), d, []string{"-c", "user.name=T", "-c", "user.email=t@t", "commit", "-am", "edit"})
	if e == nil && r.ExitCode == 0 && hostGit(t, d, "ls-tree", "HEAD", "sub") == "" {
		t.Fatal("commit removed tracked subtree")
	}
}

func TestNestedAddUndo(t *testing.T) {
	d := initSimpleRepo(t, map[string]string{"a": "a"})
	hostGit(t, d, "clone", "-q", ".", "sub")
	_, warning, _ := hostGitCmd(t, d, "add", "sub")
	hostGit(t, d, "rm", "-f", "--cached", "sub")
	r, e := Exec(context.Background(), d, []string{"add", "-A"})
	if e != nil || r.Stderr != warning {
		t.Errorf("warning %+v %v want %q", r, e, warning)
	}
	r, e = Exec(context.Background(), d, []string{"rm", "--cached", "sub"})
	if e != nil || r.ExitCode != 0 || hostGit(t, d, "ls-files", "sub") != "" {
		t.Fatalf("undo %+v %v", r, e)
	}
}

func TestNestedRoundShortRename(t *testing.T) {
	d := initSimpleRepo(t, map[string]string{"a file": "a"})
	hostGit(t, d, "mv", "a file", "b file")
	for _, flag := range []string{"--porcelain", "-s"} {
		args := []string{"status", flag}
		want := hostGit(t, d, args...)
		r, e := Exec(context.Background(), d, args)
		if e != nil || r.Stdout != want {
			t.Errorf("%v %+v %v want %q", args, r, e, want)
		}
	}
}

func TestRound15UnicodePatch(t *testing.T) {
	d := initSimpleRepo(t, map[string]string{"two café": "old\n"})
	write(t, d, "two café", "new\n")
	args := []string{"diff", "HEAD"}
	want := hostGit(t, d, args...)
	r, e := Exec(context.Background(), d, args)
	if e != nil || r.Stdout != want {
		t.Fatalf("%+v %v want %q", r, e, want)
	}
}
