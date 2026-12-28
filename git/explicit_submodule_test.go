package git

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A submodule's administrative directory is under the superproject, while
// core.worktree points back to the checkout. Both selector spellings must use
// that checkout even when the command starts elsewhere.
func TestExplicitSubmoduleConfiguredWorktree(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.invalid")
	t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	parent := t.TempDir()
	source := filepath.Join(parent, "source")
	if err := os.MkdirAll(filepath.Join(source, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"a": "top\n", "sub/a": "below\n"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(value), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "base"}} {
		if _, stderr, code := explicitHost(t, source, args...); code != 0 {
			t.Fatal(stderr)
		}
	}
	super := filepath.Join(parent, "super")
	if err := os.Mkdir(super, 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "protocol.file.allow=always", "submodule", "add", "-q", source, "sm"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qam", "base"}} {
		if _, stderr, code := explicitHost(t, super, args...); code != 0 {
			t.Fatal(stderr)
		}
	}
	for _, side := range []string{"host", "native"} {
		to := filepath.Join(parent, side)
		if _, stderr, code := explicitHost(t, parent, "-c", "protocol.file.allow=always", "clone", "-q", "--recurse-submodules", super, to); code != 0 {
			t.Fatal(stderr)
		}
		for name, value := range map[string]string{"a": "TOP changed\n", "sub/a": "LOW changed\n"} {
			if err := os.WriteFile(filepath.Join(to, "sm", name), []byte(value), 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, selector := range []string{"gitfile", "modules"} {
		for _, place := range []string{"top", "sub", "outside"} {
			for _, form := range []string{"option", "environment"} {
				for _, treeForm := range []string{"configured", "option", "environment"} {
					for _, verb := range [][]string{{"add", "."}, {"ls-tree", "HEAD"}, {"rev-parse", "--verify", "HEAD:./a"}, {"read-tree", "HEAD"}, {"write-tree"}, {"update-ref", "refs/heads/probe", "HEAD"}, {"commit-tree", "HEAD^{tree}", "-m", "probe"}} {
						var output [2]string
						var status [2]int
						for i, side := range []string{"host", "native"} {
							root := filepath.Join(parent, side)
							admin := filepath.Join(root, "sm", ".git")
							if selector == "modules" {
								admin = filepath.Join(root, ".git", "modules", "sm")
							}
							cwd := filepath.Join(root, "sm")
							if place == "sub" {
								cwd = filepath.Join(cwd, "sub")
							} else if place == "outside" {
								cwd = parent
							}
							args := append([]string{}, verb...)
							if form == "option" {
								args = append([]string{"--git-dir=" + admin}, args...)
							} else {
								t.Setenv("GIT_DIR", admin)
							}
							if treeForm == "option" {
								args = append([]string{"--work-tree=" + filepath.Join(root, "sm")}, args...)
							} else if treeForm == "environment" {
								t.Setenv("GIT_WORK_TREE", filepath.Join(root, "sm"))
							}
							var code int
							if i == 0 {
								output[i], _, code = explicitHost(t, cwd, args...)
							} else {
								index := filepath.Join(root, ".git", "modules", "sm", "index")
								beforeIndex, _ := os.ReadFile(index)
								beforeRef, _ := os.ReadFile(filepath.Join(root, ".git", "modules", "sm", "refs", "heads", "probe"))
								result, err := Exec(context.Background(), cwd, args)
								if err != nil {
									code = 128
								} else {
									output[i], code = result.Stdout, result.ExitCode
								}
								if code != 0 {
									afterIndex, _ := os.ReadFile(index)
									afterRef, _ := os.ReadFile(filepath.Join(root, ".git", "modules", "sm", "refs", "heads", "probe"))
									if string(beforeIndex) != string(afterIndex) || string(beforeRef) != string(afterRef) {
										t.Fatalf("refusal changed index or ref: %s %s %s %v", selector, place, form, verb)
									}
								}
							}
							status[i] = code
							if form == "environment" {
								if err := os.Unsetenv("GIT_DIR"); err != nil {
									t.Fatal(err)
								}
							}
							if treeForm == "environment" {
								if err := os.Unsetenv("GIT_WORK_TREE"); err != nil {
									t.Fatal(err)
								}
							}
						}
						if status[1] == 0 && (status[0] != 0 || output[0] != output[1]) {
							t.Errorf("%s %s %s %s %v: host %q, native %q", selector, place, form, treeForm, verb, output[0], output[1])
						}
					}
				}
			}
		}
	}
}
