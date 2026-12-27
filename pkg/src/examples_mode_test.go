package src_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src"
)

// Seed the index directly: Windows cannot create an executable Unix mode on disk.
func executableExamples(t *testing.T) (home, dir, next string, sub *gogit.Repository) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_OFFLINE", "1")
	seed := filepath.Join(home, "seed", "bashy")
	ex := filepath.Join(t.TempDir(), "examples")
	r, err := gogit.PlainInit(ex, false)
	if err != nil {
		t.Fatal(err)
	}
	w, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	pin := func(contents string) string {
		writeWork(t, ex, "run.sh", contents)
		if _, err := w.Add("run.sh"); err != nil {
			t.Fatal(err)
		}
		idx, err := r.Storer.Index()
		if err != nil {
			t.Fatal(err)
		}
		idx.Entries[0].Mode = filemode.Executable
		if err := r.Storer.SetIndex(idx); err != nil {
			t.Fatal(err)
		}
		h, err := w.Commit(contents, &gogit.CommitOptions{Author: &object.Signature{Name: m2AuthorName, Email: m2AuthorEmail}})
		if err != nil {
			t.Fatal(err)
		}
		return h.String()
	}
	a, b := pin("first\n"), pin("second\n")
	if _, err := gogit.PlainInit(seed, false); err != nil {
		t.Fatal(err)
	}
	url := filepath.ToSlash(ex)
	if runtime.GOOS == "windows" {
		url = "file://" + strings.TrimPrefix(url, filepath.VolumeName(ex))
	}
	writeWork(t, seed, ".gitmodules", "[submodule \"examples\"]\n\tpath = examples\n\turl = "+url+"\n")
	first := pinStack(t, seed, "one", map[string]string{"examples": a})
	next = pinStack(t, seed, "two", map[string]string{"examples": b})
	t.Setenv("BASHY_SRC_COMMIT", first)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	dir, err = src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	sub, err = gogit.PlainOpen(filepath.Join(dir, "examples"))
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestExamplesExecutableMode(t *testing.T) {
	for _, action := range []string{"fresh", "repeat", "upgrade", "edit", "staged", "mode", "parent"} {
		t.Run(action, func(t *testing.T) {
			win := runtime.GOOS == "windows"
			if action == "fresh" && !win {
				t.Skip("platform-specific mode")
			}
			home, dir, next, sub := executableExamples(t)
			cfg, err := sub.Config()
			if err != nil {
				t.Fatal(err)
			}
			core := cfg.Raw.Section("core")
			if action == "fresh" {
				if core.Option("filemode") != "false" {
					t.Fatal("missing Windows filemode setting")
				}
				return
			}
			if action == "mode" {
				core.SetOption("filemode", "true")
			} else if win {
				core.RemoveOption("filemode")
			} else {
				core.SetOption("filemode", "false")
			}
			if err := sub.SetConfig(cfg); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, "examples", "run.sh")
			if err := os.Chmod(file, 0644); err != nil {
				t.Fatal(err)
			}
			if action == "parent" {
				// self refresh-src reads parent status before it calls src.Upgrade.
				if _, changes, err := ygit.Status(dir); err != nil || len(changes) > 0 {
					t.Fatalf("parent status: %v %v", changes, err)
				}
				return
			}
			if action == "upgrade" {
				if _, err := src.Upgrade(home, "bashy", next); err != nil {
					t.Fatal(err)
				}
				if got := readWork(t, dir, "examples/run.sh"); got != "second\n" {
					t.Fatalf("upgrade: %q", got)
				}
				return
			}
			if action == "edit" || action == "staged" {
				writeWork(t, dir, "examples/run.sh", "other\n")
				if action == "staged" {
					w, err := sub.Worktree()
					if err != nil {
						t.Fatal(err)
					}
					if _, err = w.Add("run.sh"); err != nil {
						t.Fatal(err)
					}
				}
			}
			_, err = src.Fetch(home, "bashy")
			if action == "repeat" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted local edit")
			}
			if action != "mode" {
				if _, err := src.Upgrade(home, "bashy", next); err == nil {
					t.Fatal("upgrade accepted local edit")
				}
				if got := readWork(t, dir, "examples/run.sh"); got != "other\n" {
					t.Fatalf("lost edit: %q", got)
				}
			}
		})
	}
}
