package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// submoduleRepo is a superproject with a submodule at libs/s that has a
// second commit checked out (moved), a changed tracked file and an untracked
// one. registered=false drops the submodule from .git/config, as in a
// checkout that never ran `submodule init`.
func submoduleRepo(t *testing.T, registered, moved bool) string {
	t.Helper()
	needHostGit(t)
	base := t.TempDir()
	src, top := filepath.Join(base, "s"), filepath.Join(base, "p")
	for _, d := range []string{src, top} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		hostGit(t, d, "init", "-q", "-b", "main")
		write(t, d, "f", "one\n")
		hostGit(t, d, "add", "f")
		hostGit(t, d, "commit", "-qm", "one")
	}
	hostGit(t, top, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", "../s", "libs/s")
	hostGit(t, top, "commit", "-qm", "add submodule")
	if !registered {
		hostGit(t, top, "config", "--remove-section", "submodule.libs/s")
	}
	sub := filepath.Join(top, "libs", "s")
	if moved {
		write(t, sub, "f", "two\n")
		hostGit(t, sub, "commit", "-qam", "two")
	}
	write(t, top, "f", "changed\n")
	write(t, top, "libs/new", "new\n")
	return top
}

func indexAndStatus(t *testing.T, dir string) string {
	t.Helper()
	return hostGit(t, dir, "ls-files", "-s") + hostGit(t, dir, "status", "--porcelain")
}

// Adding a submodule stages the commit checked out in it, through both entry
// points: Exec (the engine) and Add (what `bashy git add` calls). Each form is
// compared with host git's index and status on the same repository.
func TestAddMovedSubmoduleMatchesHostGit(t *testing.T) {
	change := map[string]func(t *testing.T, sub string){
		"clean":     func(*testing.T, string) {},
		"modified":  func(t *testing.T, sub string) { write(t, sub, "f", "dirt\n") },
		"untracked": func(t *testing.T, sub string) { write(t, sub, "u", "u\n") },
		"removed": func(t *testing.T, sub string) {
			if err := os.RemoveAll(sub); err != nil {
				t.Fatal(err)
			}
		},
		"no checkout": func(t *testing.T, sub string) {
			if err := os.RemoveAll(sub); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(sub, 0o755); err != nil {
				t.Fatal(err)
			}
		},
	}
	for _, registered := range []bool{true, false} {
		for _, moved := range []bool{true, false} {
			for content, apply := range change {
				name := map[bool]string{true: "registered", false: "unregistered"}[registered] +
					map[bool]string{true: "/moved/", false: "/pinned/"}[moved] + content
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					top := submoduleRepo(t, registered, moved)
					apply(t, filepath.Join(top, "libs", "s"))
					index := filepath.Join(top, ".git", "index")
					before, err := os.ReadFile(index)
					if err != nil {
						t.Fatal(err)
					}
					for _, path := range []string{"libs/s", "libs/s/", "libs", ".", "-A"} {
						reset := func() {
							if err := os.WriteFile(index, before, 0o644); err != nil {
								t.Fatal(err)
							}
						}
						reset()
						hostGit(t, top, "add", path)
						want := indexAndStatus(t, top)

						reset()
						if res, err := Exec(context.Background(), top, []string{"add", path}); err != nil || res.ExitCode != 0 {
							t.Errorf("Exec add %s: %+v, %v", path, res, err)
						} else if got := indexAndStatus(t, top); got != want {
							t.Errorf("Exec add %s:\n%swant:\n%s", path, got, want)
						}

						reset()
						opts := AddOptions{RepoPath: top, Path: path}
						if path == "." || path == "-A" {
							opts = AddOptions{RepoPath: top, All: true}
						}
						if _, err := Add(opts); err != nil {
							t.Errorf("Add %s: %v", path, err)
						} else if got := indexAndStatus(t, top); got != want {
							t.Errorf("Add %s:\n%swant:\n%s", path, got, want)
						}
					}
				})
			}
		}
	}
}

// Beside a submodule every other kind of change is staged as host git does:
// a deleted file, an ignored one, a mode change and a symlink, at the top and
// below the submodule's parent folder.
func TestAddBesideSubmoduleMatchesHostGit(t *testing.T) {
	for _, registered := range []bool{true, false} {
		t.Run(map[bool]string{true: "registered", false: "unregistered"}[registered], func(t *testing.T) {
			t.Parallel()
			top := submoduleRepo(t, registered, true)
			for _, dir := range []string{"", "libs/"} {
				for _, name := range []string{"gone", "deep/gone", "mode", "unmode", "tolink", "tofile", "retarget", "tracked.ign"} {
					write(t, top, dir+name, dir+name+"\n")
				}
				for _, link := range []string{"tofile", "retarget"} {
					replaceWithSymlink(t, filepath.Join(top, dir+link), "mode")
				}
				if err := os.Chmod(filepath.Join(top, dir+"unmode"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write(t, top, ".gitignore", "*.ign\nskipped/\n")
			hostGit(t, top, "add", "-f", ".gitignore", "gone", "deep", "mode", "unmode", "tolink", "tofile", "retarget", "tracked.ign",
				"libs/gone", "libs/deep", "libs/mode", "libs/unmode", "libs/tolink", "libs/tofile", "libs/retarget", "libs/tracked.ign")
			hostGit(t, top, "commit", "-qm", "kinds")
			for _, dir := range []string{"", "libs/"} {
				for _, name := range []string{"gone", "deep", "tofile"} {
					if err := os.RemoveAll(filepath.Join(top, dir+name)); err != nil {
						t.Fatal(err)
					}
				}
				write(t, top, dir+"tofile", "a file now\n")
				replaceWithSymlink(t, filepath.Join(top, dir+"tolink"), "mode")
				replaceWithSymlink(t, filepath.Join(top, dir+"retarget"), "nowhere")
				replaceWithSymlink(t, filepath.Join(top, dir+"newlink"), "../f")
				for name, mode := range map[string]os.FileMode{"mode": 0o755, "unmode": 0o644} {
					if err := os.Chmod(filepath.Join(top, dir+name), mode); err != nil {
						t.Fatal(err)
					}
				}
				write(t, top, dir+"tracked.ign", "changed\n")
				write(t, top, dir+"new.ign", "ignored\n")
				write(t, top, dir+"skipped/x", "ignored\n")
			}
			write(t, top, ".git/info/exclude", "local\n")
			write(t, top, "local", "ignored here only\n")
			index := filepath.Join(top, ".git", "index")
			before, err := os.ReadFile(index)
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{"libs", ".", "-A"} {
				var got [3]string
				for i, add := range []func() error{
					func() error { hostGit(t, top, "add", path); return nil },
					func() error {
						res, err := Exec(context.Background(), top, []string{"add", path})
						if err == nil && res.ExitCode != 0 {
							err = errors.New(res.Stderr)
						}
						return err
					},
					func() error {
						_, err := Add(AddOptions{RepoPath: top, Path: path, All: path != "libs"})
						return err
					},
				} {
					if err := os.WriteFile(index, before, 0o644); err != nil {
						t.Fatal(err)
					}
					if err := add(); err != nil {
						t.Errorf("add %s, way %d: %v", path, i, err)
					}
					got[i] = indexAndStatus(t, top)
				}
				if got[1] != got[0] {
					t.Errorf("Exec add %s:\n%swant:\n%s", path, got[1], got[0])
				}
				if got[2] != got[0] {
					t.Errorf("Add %s:\n%swant:\n%s", path, got[2], got[0])
				}
			}
		})
	}
}

func replaceWithSymlink(t *testing.T, path, target string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlinks are not available here: %v", err)
	}
}

func TestAddFromSubdirectoryStagesTheSubmodule(t *testing.T) {
	top := submoduleRepo(t, true, true)
	head := strings.TrimSpace(hostGit(t, filepath.Join(top, "libs", "s"), "rev-parse", "HEAD"))
	if res, err := Exec(context.Background(), filepath.Join(top, "libs"), []string{"add", "s"}); err != nil || res.ExitCode != 0 {
		t.Fatalf("add: %+v, %v", res, err)
	}
	if got := hostGit(t, top, "ls-files", "-s", "libs/s"); !strings.Contains(got, head) {
		t.Fatalf("index has %q, want %s", got, head)
	}
}

// A path inside a submodule belongs to the submodule's own index. Staging it
// in the superproject would leave an index holding both libs/s and libs/s/f.
func TestAddInsideSubmoduleIsRefused(t *testing.T) {
	top := submoduleRepo(t, true, true)
	before := indexAndStatus(t, top)
	_, wantErr, wantCode := hostGitCmd(t, top, "add", "libs/s/f")
	res, err := Exec(context.Background(), top, []string{"add", "libs/s/f"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != wantCode || res.Stderr != wantErr {
		t.Errorf("got exit %d %q, want %d %q", res.ExitCode, res.Stderr, wantCode, wantErr)
	}
	if _, err := Add(AddOptions{RepoPath: top, Path: "libs/s/f"}); err == nil || !strings.Contains(err.Error(), "is in submodule 'libs/s'") {
		t.Errorf("Add: err = %v", err)
	}
	if got := indexAndStatus(t, top); got != before {
		t.Errorf("the index changed:\n%s", got)
	}
}

func TestCommitAllRecordsMovedSubmodule(t *testing.T) {
	for _, registered := range []bool{true, false} {
		top := submoduleRepo(t, registered, true)
		head := strings.TrimSpace(hostGit(t, filepath.Join(top, "libs", "s"), "rev-parse", "HEAD"))
		if _, err := Commit(CommitOptions{RepoPath: top, Message: "all", All: true, AuthorName: "t", AuthorEmail: "t@t"}); err != nil {
			t.Fatalf("registered=%v: %v", registered, err)
		}
		if got := strings.TrimSpace(hostGit(t, top, "rev-parse", "HEAD:libs/s")); got != head {
			t.Errorf("registered=%v: committed pin %s, want %s", registered, got, head)
		}
		if got := hostGit(t, top, "status", "--porcelain"); got != "?? libs/new\n" {
			t.Errorf("registered=%v: status %q", registered, got)
		}
	}
}

// The -z forms print names raw and NUL-terminated, byte for byte as host git.
func TestNulTerminatedListingsMatchHostGit(t *testing.T) {
	top := submoduleRepo(t, true, true)
	write(t, top, "sp ace", "x\n")
	write(t, top, "sub/dir", "x\n")
	write(t, top, "caf\u00e9", "x\n")
	hostGit(t, top, "add", "-A")
	hostGit(t, top, "commit", "-qm", "names")
	write(t, top, "sp ace", "y\n")
	write(t, top, "caf\u00e9", "y\n")
	write(t, top, "added", "a\n")
	hostGit(t, top, "rm", "-q", "f")
	hostGit(t, top, "add", "sp ace", "caf\u00e9", "added")
	write(t, top, "sub/dir", "worktree\n")
	for _, args := range [][]string{
		{"ls-files", "--stage", "-z"},
		{"ls-files", "-s", "-z"},
		{"ls-files", "-sz"},
		{"ls-files", "-z", "--stage", "--", "caf\u00e9"},
		{"ls-files", "--stage", "-z", "--", "sub"},
		{"ls-files", "--stage", "-z", "--", "libs/s"},
		{"ls-files", "--stage", "-z", "--", "absent"},
		{"ls-files", "--stage"},
		{"ls-files", "-z"},
		{"diff", "-z", "--name-only"},
		{"diff", "--cached", "-z", "--name-only", "--no-renames"},
		{"diff", "--cached", "--name-only", "-z", "--diff-filter=ACMR"},
		{"diff", "--cached", "--name-only", "-z", "--diff-filter=A", "--no-renames"},
		{"diff", "--cached", "--name-only", "-z", "--diff-filter=d", "--no-renames"},
		{"diff", "--cached", "--name-only", "-z", "--diff-filter", "D", "--no-renames"},
		{"diff", "--cached", "--name-only", "-z", "--diff-filter=ACMR", "--", "sub"},
		{"diff", "--cached", "--name-only", "--diff-filter=ACMR"},
		{"diff", "--name-only", "-z", "--no-renames", "HEAD~1", "HEAD"},
	} {
		want := hostGit(t, top, args...)
		res, err := Exec(context.Background(), top, args)
		if err != nil {
			t.Errorf("%q: %v", args, err)
		} else if res.ExitCode != 0 || res.Stdout != want {
			t.Errorf("%q:\n got %q\nwant %q", args, res.Stdout, want)
		}
	}
	// -z with a form that is not served stays a refusal, never a wrong answer.
	if _, err := Exec(context.Background(), top, []string{"diff", "--cached", "--stat", "-z"}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("diff --stat -z: err = %v, want ErrUnsupported", err)
	}
}
