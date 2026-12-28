package weave

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSavedWorkerContent(t *testing.T) {
	for _, mode := range []string{"merge", "external", "color", "textconv", "nested", "unborn", "submodule"} {
		t.Run(mode, func(t *testing.T) {
			root, ws, run, store := saveRunFixture(t)
			saveGit(t, root, "remote", "remove", "origin")
			write := func(name, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0644); err != nil {
					t.Fatal(err)
				}
			}
			bundle := false
			switch mode {
			case "merge":
				bundle = true
				saveGit(t, ws, "checkout", "-qb", "other", "HEAD^", "-f")
				write("work.txt", "other\n")
				saveGit(t, ws, "commit", "-qam", "other")
				saveGit(t, ws, "checkout", "-q", "main")
				if exec.Command("/usr/bin/git", "-C", ws, "merge", "other").Run() == nil {
					t.Fatal("expected conflict")
				}
				write("work.txt", "resolved\n")
				saveGit(t, ws, "commit", "-qam", "resolved merge")
			case "external":
				saveGit(t, ws, "config", "diff.external", "true")
			case "color":
				saveGit(t, ws, "config", "color.ui", "always")
			case "textconv":
				write(".gitattributes", "*.txt diff=custom\n")
				saveGit(t, ws, "config", "diff.custom.textconv", "true")
				saveGit(t, ws, "config", "diff.noprefix", "true")
			case "nested", "unborn", "submodule":
				bundle = true
				if mode == "unborn" {
					saveGit(t, ws, "init", "-q", "inner")
				} else if mode == "nested" {
					saveGit(t, ws, "clone", "-q", root, "inner")
				} else {
					saveGit(t, ws, "-c", "protocol.file.allow=always", "submodule", "add", "-q", root, "inner")
					saveGit(t, ws, "commit", "-qm", "module")
				}
				write("inner/work.txt", "inner changes\n")
				write("inner/new", "extra\n")
			}
			where, err := saveRunWork(run)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(store, "reaped", "demo-3")
			if bundle {
				if !strings.Contains(where, ".bundle") {
					t.Fatalf("missing bundle: %s", where)
				}
				restored := filepath.Join(t.TempDir(), "restored")
				saveGit(t, root, "clone", "-q", path+".bundle", restored)
				for _, name := range []string{"work.txt", "new.txt", "inner/work.txt", "inner/new"} {
					if want, e := os.ReadFile(filepath.Join(ws, name)); e == nil {
						got, e := os.ReadFile(filepath.Join(restored, name))
						if e != nil || string(got) != string(want) {
							t.Errorf("restore %s: %v", name, e)
						}
					}
				}
				saveGit(t, restored, "merge-base", "--is-ancestor", strings.TrimSpace(saveGit(t, ws, "rev-parse", "HEAD")), "HEAD")
			} else {
				data, e := os.ReadFile(path + ".patch")
				if e != nil || strings.Contains(string(data), "\x1b") || !strings.Contains(string(data), "diff --git a/work.txt b/work.txt") || !strings.Contains(string(data), "unstaged work") {
					t.Fatalf("patch did not preserve changes: %v", e)
				}
			}
		})
	}
}

func TestSaveRefusesLossyRestore(t *testing.T) {
	root, worker, run, _ := saveRunFixture(t)
	saveGit(t, root, "remote", "remove", "origin")
	if err := os.WriteFile(filepath.Join(worker, ".gitattributes"), []byte("work.txt text eol=crlf\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// A merge forces a bundle checkout, where the EOL rule changes the bytes.
	saveGit(t, worker, "checkout", "-qb", "side", "HEAD^", "-f")
	saveGit(t, worker, "commit", "--allow-empty", "-qm", "side")
	saveGit(t, worker, "checkout", "-q", "main")
	saveGit(t, worker, "merge", "-qm", "merge", "side")
	if err := os.WriteFile(filepath.Join(worker, "work.txt"), []byte("mine\n"), 0644); err != nil {
		t.Fatal(err)
	}
	where, err := saveRunWork(run)
	if err == nil || !strings.Contains(err.Error(), "not saved") || where != "" {
		t.Fatalf("incorrectly saved: %s %v", where, err)
	}
	if data, err := os.ReadFile(filepath.Join(worker, "work.txt")); err != nil || string(data) != "mine\n" {
		t.Fatal("worker work lost")
	}
}
