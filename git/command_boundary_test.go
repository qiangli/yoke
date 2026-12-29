package git

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLastGuards(t *testing.T) {
	for _, tc := range []struct {
		kind string
		args []string
	}{
		{"identity", []string{"commit", "--allow-empty", "-m", "sample"}},
		{"hook", []string{"status"}},
		{"grafts", []string{"rev-list", "HEAD"}},
		{"stdin", []string{"hash-object", "--stdin", "--stdin"}},
		{"threshold", []string{"-c", "core.bigFileThreshold=-3", "hash-object", "hello.txt"}},
		{"expression", []string{"grep", "("}},
		{"template", []string{"init", "target"}},
		{"index", []string{"add", "hello.txt"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			d := setupTestRepo(t)
			before := runHostApply(t, d, "rev-parse", "HEAD")
			switch tc.kind {
			case "identity":
				t.Setenv("GIT_AUTHOR_NAME", "<;, >")
			case "hook":
				stamp := time.Now().Add(time.Minute)
				if err := os.Chtimes(filepath.Join(d, "hello.txt"), stamp, stamp); err != nil {
					t.Fatal(err)
				}
				lastWrite(t, d, ".git/hooks/post-index-change", "#!/bin/sh\nexit 0\n")
			case "grafts":
				lastWrite(t, d, ".git/info/grafts", before)
			case "expression":
				lastWrite(t, d, "hello.txt", "func demo()\n")
			case "template":
				tmp := t.TempDir()
				lastWrite(t, tmp, "info/exclude", "cache\n")
				lastWrite(t, tmp, "config", "[core]\n\tbare = true\n")
				t.Setenv("GIT_TEMPLATE_DIR", tmp)
			case "index":
				t.Setenv("GIT_INDEX_VERSION", "9")
				if err := os.Remove(filepath.Join(d, ".git/index")); err != nil {
					t.Fatal(err)
				}
			}
			r, e := Exec(WithCommandInput(t.Context(), strings.NewReader("blob")), d, tc.args)
			if e == nil && r.ExitCode == 0 {
				t.Errorf("accepted %v: %+v", tc.args, r)
			}
			if e != nil && !errors.Is(e, ErrUnsupported) && !strings.Contains(e.Error(), "nothing was changed") {
				t.Error(e)
			}
			if before != runHostApply(t, d, "rev-parse", "HEAD") {
				t.Error("HEAD changed")
			}
			if _, err := os.Stat(filepath.Join(d, "target")); !os.IsNotExist(err) {
				t.Error("created destination")
			}
		})
	}
}

func TestLastMissingObject(t *testing.T) {
	d := setupTestRepo(t)
	id := strings.Repeat("a1", 20)
	name := "refs/heads/lost"
	lastWrite(t, d, ".git/"+name, id+"\n")
	r, e := Exec(t.Context(), d, []string{"for-each-ref"})
	if e != nil || r.ExitCode != 128 || r.Stderr != "fatal: missing object "+id+" for "+name+"\n" {
		t.Errorf("%+v %v", r, e)
	}
	r, e = Exec(t.Context(), d, []string{"update-ref", "-d", name})
	if e != nil || r.ExitCode != 0 {
		t.Errorf("%+v %v", r, e)
	}
}

func TestAddExistingIndexVersion(t *testing.T) {
	d := setupTestRepo(t)
	t.Setenv("GIT_INDEX_VERSION", "9")
	lastWrite(t, d, "hello.txt", "changed\n")
	r, e := Exec(t.Context(), d, []string{"add", "hello.txt"})
	if e != nil || r.ExitCode != 0 || r.Stderr != "" || runHostApply(t, d, "show", ":hello.txt") != "changed\n" {
		t.Errorf("add: %+v %v", r, e)
	}
	index := filepath.Join(d, ".git", "index")
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	r, e = Exec(t.Context(), d, []string{"add", "-n", "hello.txt"})
	if _, err := os.Stat(index); e != nil || r.ExitCode != 0 || !os.IsNotExist(err) {
		t.Errorf("dry run: %+v %v stat=%v", r, e, err)
	}
}
