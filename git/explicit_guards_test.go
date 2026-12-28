package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExplicitSelectorRefusalsLeaveIndexAndRefs(t *testing.T) {
	_, repo := explicitFixture(t)
	outside := t.TempDir()
	bare := filepath.Join(t.TempDir(), "bare.git")
	if _, stderr, code := explicitHost(t, outside, "clone", "-q", "--bare", repo, bare); code != 0 {
		t.Fatal(stderr)
	}
	selected := "--git-dir=" + filepath.Join(repo, ".git")
	for _, tc := range []struct {
		name  string
		cwd   string
		args  []string
		setup func(*testing.T)
	}{
		{"bare add", outside, []string{"--git-dir=" + bare, "add", "items"}, nil},
		{"bare read-tree", outside, []string{"--git-dir=" + bare, "read-tree", "HEAD"}, nil},
		{"bare write-tree", outside, []string{"--git-dir=" + bare, "write-tree"}, nil},
		{"object directory", outside, []string{selected, "add", "items"}, func(t *testing.T) { t.Setenv("GIT_OBJECT_DIRECTORY", t.TempDir()) }},
		{"index is directory", outside, []string{selected, "read-tree", "HEAD"}, func(t *testing.T) { t.Setenv("GIT_INDEX_FILE", t.TempDir()) }},
		{"relative index object", outside, []string{selected, "write-tree"}, func(t *testing.T) { t.Setenv("GIT_INDEX_FILE", "private-index") }},
		{"unsupported object option", outside, []string{selected, "write-tree", "--prefix=x"}, nil},
		{"relative hook path", outside, []string{"-c", "core.hooksPath=relative", selected, "--work-tree=" + outside, "add", "items"}, nil},
		{"config environment", outside, []string{selected, "update-ref", "refs/heads/probe", "HEAD"}, func(t *testing.T) {
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "core.worktree")
			t.Setenv("GIT_CONFIG_VALUE_0", outside)
		}},
		{"common directory", outside, []string{selected, "update-ref", "refs/heads/probe", "HEAD"}, func(t *testing.T) { t.Setenv("GIT_COMMON_DIR", t.TempDir()) }},
		{"parent object name", outside, []string{selected, "rev-parse", "--verify", "HEAD:../items"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup(t)
			}
			beforeIndex, _ := os.ReadFile(filepath.Join(repo, ".git", "index"))
			beforeHead, _ := os.ReadFile(filepath.Join(repo, ".git", "HEAD"))
			beforeRef, _ := os.ReadFile(filepath.Join(repo, ".git", "refs", "heads", "probe"))
			result, err := Exec(context.Background(), tc.cwd, tc.args)
			if err == nil && result != nil && result.ExitCode == 0 {
				t.Fatalf("accepted unsafe form %v", tc.args)
			}
			afterIndex, _ := os.ReadFile(filepath.Join(repo, ".git", "index"))
			afterHead, _ := os.ReadFile(filepath.Join(repo, ".git", "HEAD"))
			afterRef, _ := os.ReadFile(filepath.Join(repo, ".git", "refs", "heads", "probe"))
			if string(beforeIndex) != string(afterIndex) || string(beforeHead) != string(afterHead) || string(beforeRef) != string(afterRef) {
				t.Fatal("refusal changed the index or a ref")
			}
		})
	}
}

func TestSymbolicRefMessageWritesHeadReflog(t *testing.T) {
	host, native := explicitFixture(t)
	last := func(root string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, ".git", "logs", "HEAD"))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		return lines[len(lines)-1]
	}
	for _, side := range []string{host, native} {
		if _, stderr, code := explicitHost(t, side, "branch", "other"); code != 0 {
			t.Fatal(stderr)
		}
	}
	if _, stderr, code := explicitHost(t, host, "symbolic-ref", "-m", "moved", "HEAD", "refs/heads/other"); code != 0 {
		t.Fatal(stderr)
	}
	if _, stderr, code := explicitNative(t, native, "symbolic-ref", "-m", "moved", "HEAD", "refs/heads/other"); code != 0 {
		t.Fatal(stderr)
	}
	if got, want := last(native), last(host); got != want {
		t.Fatalf("HEAD reflog differs:\nnative %q\nhost   %q", got, want)
	}
}

// Exercise worktree precedence across selector spelling, current folder, and
// the object and index verbs. A native refusal is valid only before a write.
func TestExplicitConfiguredWorktreeMatrix(t *testing.T) {
	for _, setting := range []string{"absolute", "relative", "missing", "foreign", "bare"} {
		t.Run(setting, func(t *testing.T) {
			host, native := explicitFixture(t)
			for _, root := range []string{host, native} {
				if err := os.Mkdir(filepath.Join(root, "sub"), 0755); err != nil {
					t.Fatal(err)
				}
				cfg := filepath.Join(root, ".git", "config")
				key, value := "core.worktree", root
				switch setting {
				case "relative":
					value = ".."
				case "missing":
					value = filepath.Join(root, "missing")
				case "foreign":
					value = root + "-foreign"
					if err := os.Mkdir(value, 0755); err != nil {
						t.Fatal(err)
					}
					if _, stderr, code := explicitHost(t, value, "init", "-q"); code != 0 {
						t.Fatal(stderr)
					}
				case "bare":
					key, value = "core.bare", "true"
				}
				if _, stderr, code := explicitHost(t, root, "config", "--file", cfg, key, value); code != 0 {
					t.Fatal(stderr)
				}
			}
			outside := t.TempDir()
			for _, place := range []string{"top", "below", "outside"} {
				for _, form := range []string{"option", "variable"} {
					for _, verb := range [][]string{{"add", "items"}, {"ls-tree", "HEAD"}, {"rev-parse", "--verify", "HEAD:./items"}, {"read-tree", "HEAD"}, {"write-tree"}, {"update-ref", "refs/heads/probe", "HEAD"}, {"commit-tree", "HEAD^{tree}", "-m", "probe"}} {
						var out [2]string
						var code [2]int
						for i, root := range []string{host, native} {
							cwd := root
							switch place {
							case "below":
								cwd = filepath.Join(root, "sub")
							case "outside":
								cwd = outside
							}
							args := append([]string{}, verb...)
							if form == "option" {
								args = append([]string{"--git-dir=" + filepath.Join(root, ".git")}, args...)
							} else {
								t.Setenv("GIT_DIR", filepath.Join(root, ".git"))
							}
							index := filepath.Join(root, ".git", "index")
							beforeIndex, _ := os.ReadFile(index)
							ref := filepath.Join(root, ".git", "refs", "heads", "probe")
							beforeRef, refErr := os.ReadFile(ref)
							if i == 0 {
								out[i], _, code[i] = explicitHost(t, cwd, args...)
							} else {
								res, err := Exec(context.Background(), cwd, args)
								if err != nil {
									code[i] = 128
								} else {
									out[i], code[i] = res.Stdout, res.ExitCode
								}
								if code[i] != 0 {
									afterIndex, _ := os.ReadFile(index)
									afterRef, _ := os.ReadFile(ref)
									if string(beforeIndex) != string(afterIndex) || string(beforeRef) != string(afterRef) {
										t.Fatalf("refusal changed index or ref: %s %s %v", place, form, verb)
									}
								}
							}
							if form == "variable" {
								t.Setenv("GIT_DIR", "")
							}
							if err := os.WriteFile(index, beforeIndex, 0644); err != nil {
								t.Fatal(err)
							}
							if refErr == nil {
								if err := os.WriteFile(ref, beforeRef, 0644); err != nil {
									t.Fatal(err)
								}
							} else if err := os.Remove(ref); err != nil && !os.IsNotExist(err) {
								t.Fatal(err)
							}
						}
						if code[1] == 0 && (code[0] != 0 || out[0] != out[1]) {
							t.Errorf("%s %s %v: host (%d,%q), native (%d,%q)", place, form, verb, code[0], out[0], code[1], out[1])
						}
					}
				}
			}
		})
	}
}

func TestExplicitLinkedWorktreeConfig(t *testing.T) {
	host, native := explicitFixture(t)
	outside := t.TempDir()
	for _, root := range []string{host, native} {
		linked := root + "-linked"
		if _, stderr, code := explicitHost(t, root, "worktree", "add", "-q", "--detach", linked); code != 0 {
			t.Fatal(stderr)
		}
		admin, err := resolveGitDir(linked)
		if err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{
			{"config", "--file", filepath.Join(root, ".git", "config"), "extensions.worktreeConfig", "true"},
			{"config", "--file", filepath.Join(admin, "config.worktree"), "core.worktree", linked},
		} {
			if _, stderr, code := explicitHost(t, root, args...); code != 0 {
				t.Fatal(stderr)
			}
		}
	}
	for _, selector := range []string{"gitfile", "admin"} {
		for _, cwdForm := range []string{"top", "outside"} {
			for _, verb := range [][]string{{"add", "items"}, {"ls-tree", "HEAD"}, {"rev-parse", "--verify", "HEAD:./items"}, {"read-tree", "HEAD"}, {"write-tree"}, {"update-ref", "refs/heads/probe", "HEAD"}, {"commit-tree", "HEAD^{tree}", "-m", "probe"}} {
				var out [2]string
				var code [2]int
				for i, root := range []string{host, native} {
					linked := root + "-linked"
					admin := filepath.Join(linked, ".git")
					if selector == "admin" {
						var err error
						admin, err = resolveGitDir(linked)
						if err != nil {
							t.Fatal(err)
						}
					}
					cwd := linked
					if cwdForm == "outside" {
						cwd = outside
					}
					args := append([]string{"--git-dir=" + admin}, verb...)
					if i == 0 {
						out[i], _, code[i] = explicitHost(t, cwd, args...)
					} else {
						indexAdmin, err := resolveGitDir(linked)
						if err != nil {
							t.Fatal(err)
						}
						index := filepath.Join(indexAdmin, "index")
						before, _ := os.ReadFile(index)
						res, err := Exec(context.Background(), cwd, args)
						if err != nil {
							code[i] = 128
						} else {
							out[i], code[i] = res.Stdout, res.ExitCode
						}
						if code[i] != 0 {
							after, _ := os.ReadFile(index)
							if string(before) != string(after) {
								t.Fatalf("refusal changed linked index: %s %s %v", selector, cwdForm, verb)
							}
						}
					}
				}
				if code[1] == 0 && (code[0] != 0 || out[0] != out[1]) {
					t.Errorf("%s %s %v: host (%d,%q), native (%d,%q)", selector, cwdForm, verb, code[0], out[0], code[1], out[1])
				}
			}
		}
	}
}

func TestExplicitRelativeIndexFromSubfolder(t *testing.T) {
	host, native := explicitFixture(t)
	var trees [2]string
	for i, repo := range []string{host, native} {
		if err := os.Mkdir(filepath.Join(repo, "sub"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "sub", "item"), []byte("old\n"), 0644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"add", "sub/item"}, {"commit", "-qm", "sub item"}} {
			if _, stderr, code := explicitHost(t, repo, args...); code != 0 {
				t.Fatal(stderr)
			}
		}
		tree := filepath.Join(t.TempDir(), "tree")
		cwd := filepath.Join(tree, "sub")
		if err := os.MkdirAll(cwd, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(tree, "alt"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, "item"), []byte("new\n"), 0644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GIT_INDEX_FILE", "alt/index")
		args := []string{"--git-dir=" + filepath.Join(repo, ".git"), "--work-tree=" + tree}
		if _, stderr, code := explicitHost(t, cwd, append(append([]string{}, args...), "read-tree", "HEAD")...); code != 0 {
			t.Fatal(stderr)
		}
		index := filepath.Join(tree, "alt", "index")
		before, err := os.ReadFile(index)
		if err != nil {
			t.Fatal(err)
		}
		add := append(append([]string{}, args...), "add", "item")
		if i == 0 {
			if _, stderr, code := explicitHost(t, cwd, add...); code != 0 {
				t.Fatal(stderr)
			}
		} else {
			result, err := Exec(context.Background(), cwd, add)
			if err != nil || result.ExitCode != 0 {
				after, _ := os.ReadFile(index)
				if string(after) != string(before) {
					t.Fatal("refused relative index add changed the index")
				}
				return
			}
		}
		trees[i], _, _ = explicitHost(t, cwd, append(append([]string{}, args...), "write-tree")...)
		if err := os.Unsetenv("GIT_INDEX_FILE"); err != nil {
			t.Fatal(err)
		}
	}
	if trees[0] != trees[1] {
		t.Fatalf("relative subfolder indexes differ: host %q native %q", trees[0], trees[1])
	}
}

func TestEmptyRepositorySelectorEnvironment(t *testing.T) {
	_, repo := explicitFixture(t)
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "")
			_, _, hostCode := explicitHost(t, repo, "rev-parse", "--verify", "HEAD")
			_, _, nativeCode := explicitNative(t, repo, "rev-parse", "--verify", "HEAD")
			if hostCode == 0 || nativeCode == 0 {
				t.Fatalf("empty %s: host exit %d, native exit %d", key, hostCode, nativeCode)
			}
		})
	}
}

func TestExplicitConditionalIncludeRefusedBeforeRefWrite(t *testing.T) {
	_, repo := explicitFixture(t)
	configPath := filepath.Join(repo, ".git", "config")
	f, err := os.OpenFile(configPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\n[includeIf \"gitdir:*/\"]\n\tpath = absent-config\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	ref := filepath.Join(repo, ".git", "refs", "heads", "probe")
	result, err := Exec(context.Background(), t.TempDir(), []string{"--git-dir=" + filepath.Join(repo, ".git"), "update-ref", "refs/heads/probe", "HEAD"})
	if err == nil && result != nil && result.ExitCode == 0 {
		t.Fatal("accepted conditional config include")
	}
	if _, err := os.Stat(ref); !os.IsNotExist(err) {
		t.Fatalf("ref created after refusal: %v", err)
	}
}

func TestRoundThreeOperands(t *testing.T) {
	host, native := explicitFixture(t)
	for _, root := range []string{host, native} {
		if err := os.WriteFile(filepath.Join(root, "items"), []byte("changed"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"commit", "-am", "fix a/../b path"}, {"log", "--grep=x/../y"}, {"init", "-q", "new/a/b"}, {"clone", "-q", host, "new/deep/dir"}} {
		h, he, hc := explicitHost(t, host, args...)
		n, ne, nc := explicitNative(t, native, args...)
		if hc != 0 || nc != hc {
			t.Errorf("%s status host %d %s native %d %s", args[0], hc, he, nc, ne)
		}
		if args[0] == "log" && h != n {
			t.Error("log differs")
		}
	}
	for _, dir := range []string{".", "new/deep/dir", "new/a/b"} {
		for _, args := range [][]string{{"symbolic-ref", "HEAD"}, {"ls-files", "--stage"}} {
			h, _, hc := explicitHost(t, filepath.Join(host, dir), args...)
			n, _, nc := explicitHost(t, filepath.Join(native, dir), args...)
			if h != n || hc != nc {
				t.Errorf("%s %v differs", dir, args)
			}
		}
	}
}

func TestRoundThreeSymbolicLog(t *testing.T) {
	for _, reason := range [][]string{nil, {"-m", "select"}} {
		for _, branch := range []string{"main", "unborn"} {
			host, native := explicitFixture(t)
			args := append([]string{"symbolic-ref"}, reason...)
			args = append(args, "HEAD", "refs/heads/"+branch)
			changes := func(root string, run func(*testing.T, string, ...string) (string, string, int)) string {
				path := filepath.Join(root, ".git", "logs", "HEAD")
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				out, stderr, c := run(t, root, args...)
				if c != 0 || out != "" || stderr != "" {
					t.Fatal(out, stderr, c)
				}
				after, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimPrefix(string(after), string(before))
			}
			if changes(host, explicitHost) != changes(native, explicitNative) {
				t.Errorf("log append differs for %v", args)
			}
		}
	}
}

func TestInheritedGitSettings(t *testing.T) {
	host, native := explicitFixture(t)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_0", "Count")
	for _, params := range []string{"", "'user.name=Old Form'", "'user.name'='New Form'"} {
		t.Setenv("GIT_CONFIG_PARAMETERS", params)
		args := []string{"config", "--get", "user.name"}
		h, he, hc := explicitHost(t, host, args...)
		n, ne, nc := explicitNative(t, native, args...)
		if h != n || he != ne || hc != nc {
			t.Errorf("config result differs for fixture %q", params)
		}
	}
}

func TestClusteredMessageAndLogFormat(t *testing.T) {
	host, native := explicitFixture(t)
	for _, args := range [][]string{{"commit", "--allow-empty", "-qm", "a/../b"}, {"log", "-1", "--format=%H a/../b"}} {
		h, he, hc := explicitHost(t, host, args...)
		n, ne, nc := explicitNative(t, native, args...)
		if h != n || he != ne || hc != nc {
			t.Errorf("host %q %q %d; native %q %q %d", h, he, hc, n, ne, nc)
		}
	}
}
