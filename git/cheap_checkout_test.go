package git

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// git-clone(1): --shared starts without any objects of its own, borrowing
// the local repository's objects via objects/info/alternates.
func TestCloneShared(t *testing.T) {
	needHostGit(t)
	for _, state := range []string{"branch", "detached", "bare", "packed"} {
		t.Run(state, func(t *testing.T) {
			root := t.TempDir()
			src := filepath.Join(root, "source")
			hostGit(t, root, "init", "-b", "main", src)
			write(t, src, "file", "first\n")
			hostGit(t, src, "add", ".")
			hostGit(t, src, "commit", "-m", "first")
			hostGit(t, src, "branch", "other")
			hostGit(t, src, "tag", "v1")
			if state == "detached" {
				hostGit(t, src, "checkout", "--detach")
				write(t, src, "file", "detached\n")
				hostGit(t, src, "commit", "-am", "detached")
			}
			if state == "packed" {
				hostGit(t, src, "gc")
			}
			if state == "bare" {
				bare := filepath.Join(root, "bare")
				hostGit(t, root, "clone", "--bare", src, bare)
				src = bare
			}
			oracle := filepath.Join(root, "oracle")
			hostGit(t, root, "clone", "--shared", src, oracle)
			for _, form := range []string{"--shared", "-s", "typed"} {
				t.Run(form, func(t *testing.T) {
					dst := filepath.Join(root, strings.TrimLeft(form, "-"))
					if form == "typed" {
						if _, err := Clone(CloneOptions{URL: src, Path: dst, Shared: true}); err != nil {
							t.Fatal(err)
						}
					} else {
						res, err := Exec(context.Background(), root, []string{"clone", form, filepath.Base(src), dst})
						if err != nil || res.ExitCode != 0 {
							t.Fatalf("clone: %+v, %v", res, err)
						}
					}
					if got, want := readFile(t, dst, ".git/objects/info/alternates"), readFile(t, oracle, ".git/objects/info/alternates"); got != want {
						t.Fatalf("alternates = %q, want %q", got, want)
					}
					err := filepath.WalkDir(filepath.Join(dst, ".git/objects"), func(p string, d fs.DirEntry, err error) error {
						if err != nil {
							return err
						}
						if !d.IsDir() && filepath.Base(p) != "alternates" {
							t.Errorf("copied object: %s", p)
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					for _, args := range [][]string{{"rev-parse", "HEAD"}, {"show", "HEAD:file"}, {"status", "--porcelain"}, {"rev-parse", "refs/remotes/origin/main", "refs/remotes/origin/other", "refs/tags/v1"}} {
						got, want := hostGit(t, dst, args...), hostGit(t, oracle, args...)
						if got != want {
							t.Errorf("%v = %q, want %q", args, got, want)
						}
					}
					repo, err := openRepo(dst)
					if err != nil {
						t.Fatal(err)
					}
					head, err := repo.Head()
					if err != nil {
						t.Fatal(err)
					}
					commit, err := repo.CommitObject(head.Hash())
					if err != nil {
						t.Fatal(err)
					}
					file, err := commit.File("file")
					if err != nil {
						t.Fatal(err)
					}
					contents, err := file.Contents()
					if err != nil || contents != readFile(t, oracle, "file") {
						t.Fatalf("borrowed blob = %q, %v", contents, err)
					}
					res, err := Exec(context.Background(), dst, []string{"rev-parse", "HEAD"})
					if err != nil || res.ExitCode != 0 || res.Stdout != hostGit(t, oracle, "rev-parse", "HEAD") {
						t.Fatalf("native reopen: %+v %v", res, err)
					}
				})
			}
		})
	}
}

// git-worktree(1): detach even when the start point names a checked-out
// branch; -b creates a branch at the given commit or HEAD; a positional
// branch checks it out, and a path alone creates the basename branch.
func TestWorktreeAddForms(t *testing.T) {
	needHostGit(t)
	for _, tc := range []struct {
		name       string
		flags, rev []string
		head       string
	}{
		{"detach-commit", []string{"--detach"}, []string{"HEAD~1"}, ""},
		{"detach-branch", []string{"--detach"}, []string{"main"}, ""},
		{"detach-default", []string{"-d"}, nil, ""},
		{"new-start", []string{"-b", "new"}, []string{"HEAD~1"}, "refs/heads/new"},
		{"new-default", []string{"-b", "new"}, nil, "refs/heads/new"},
		{"branch", nil, []string{"other"}, "refs/heads/other"},
		{"path", nil, nil, "refs/heads/checkout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var outputs []string
			for _, native := range []bool{false, true} {
				root := t.TempDir()
				src := filepath.Join(root, "source")
				dst := filepath.Join(root, "checkout")
				hostGit(t, root, "init", "-b", "main", src)
				write(t, src, "file", "first\n")
				hostGit(t, src, "add", ".")
				hostGit(t, src, "commit", "-m", "first")
				hostGit(t, src, "branch", "other")
				write(t, src, "file", "second\n")
				hostGit(t, src, "commit", "-am", "second")
				args := append([]string{"worktree", "add"}, tc.flags...)
				args = append(args, dst)
				args = append(args, tc.rev...)
				if native {
					res, err := Exec(context.Background(), src, args)
					if err != nil || res.ExitCode != 0 {
						t.Fatalf("add: %+v %v", res, err)
					}
					if st := openWorktreeStatus(t, dst); !st.IsClean() {
						t.Errorf("native status: %v", st)
					}
				} else {
					hostGit(t, src, args...)
				}
				head := readFile(t, src, ".git/worktrees/checkout/HEAD")
				if tc.head != "" && head != "ref: "+tc.head+"\n" {
					t.Errorf("HEAD=%q", head)
				}
				if tc.head == "" && strings.HasPrefix(head, "ref:") {
					t.Errorf("not detached: %s", head)
				}
				outputs = append(outputs, readFile(t, dst, "file")+hostGit(t, dst, "status", "--porcelain"))
				if _, err := os.Stat(filepath.Join(src, ".git/worktrees/checkout/objects")); !os.IsNotExist(err) {
					t.Errorf("worktree has own objects: %v", err)
				}
			}
			if outputs[0] != outputs[1] {
				t.Errorf("native %q != git %q", outputs[1], outputs[0])
			}
		})
	}
}

func TestWorktreeAddRejectsInvalidForms(t *testing.T) {
	needHostGit(t)
	for _, tc := range []struct {
		name       string
		flags, rev []string
	}{
		{"existing-new-branch", []string{"-b", "main"}, nil},
		{"invalid-new-branch", []string{"-b", "bad..name"}, nil},
		{"empty-new-branch", []string{"-b", ""}, nil},
		{"conflicting-options", []string{"--detach", "-b", "new"}, nil},
		{"missing-start", []string{"-b", "new"}, []string{"missing"}},
		{"branch-in-use", nil, []string{"main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := t.TempDir()
			hostGit(t, src, "init", "-b", "main")
			write(t, src, "file", "first\n")
			hostGit(t, src, "add", ".")
			hostGit(t, src, "commit", "-m", "first")
			dst := filepath.Join(t.TempDir(), "checkout")
			before := hostGit(t, src, "show-ref")
			args := append([]string{"worktree", "add"}, tc.flags...)
			args = append(args, dst)
			args = append(args, tc.rev...)
			res, err := Exec(context.Background(), src, args)
			if err != nil || res.ExitCode != 128 {
				t.Fatalf("expected fatal refusal: %+v %v", res, err)
			}
			if after := hostGit(t, src, "show-ref"); after != before {
				t.Errorf("refs changed on failure: %s", after)
			}
			if _, err := os.Stat(dst); !os.IsNotExist(err) {
				t.Errorf("failed add left checkout: %v", err)
			}
		})
	}
}
