package git

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func compareLast(t *testing.T, d string, args ...string) {
	t.Helper()
	want := runHostApply(t, d, args...)
	r, e := Exec(t.Context(), d, args)
	if e != nil || r.ExitCode != 0 || r.Stdout != want {
		t.Errorf("%q want %q got %+v %v", args, want, r, e)
	}
}
func TestLastOutput(t *testing.T) {
	d := setupTestRepo(t)
	for _, p := range []string{"dir/a/b/end", "dir/a/peer", "dir/sibling", "next/f"} {
		lastWrite(t, d, p, "x")
	}
	runHostApply(t, d, "add", ".")
	tree := strings.TrimSpace(runHostApply(t, d, "write-tree"))
	for _, opts := range [][]string{{"-t", tree, "dir/a/b"}, {tree, "dir", "dir/a/b"}, {tree, "dir/a", "dir/a//", "dir/a/peer"}} {
		compareLast(t, d, append([]string{"ls-tree", "--name-only"}, opts...)...)
	}
	runHostApply(t, d, "branch", "--track", "local", "HEAD")
	compareLast(t, d, "branch", "-v")
	compareLast(t, d, "branch", "-vv")
	compareLast(t, d, "rev-parse", "--symbolic-full-name", "HEAD")
	if name, _ := defFuncName("fn " + strings.Repeat("界", 40)); name != "fn "+strings.Repeat("界", 25) {
		t.Errorf("partial character: %q", name)
	}
}
func TestLastQuoted(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows file names cannot hold a tab, a quote or a line break")
	}
	d := setupTestRepo(t)
	names := []string{"z\t\" test", "log\nentry", "雪"}
	for _, name := range names {
		lastWrite(t, d, name, "original")
	}
	for _, args := range [][]string{{"update-index", "--add", names[0]}, {"add", "."}} {
		r, e := Exec(t.Context(), d, args)
		if e != nil || r.ExitCode != 0 {
			t.Errorf("%q %+v %v", args, r, e)
		}
	}
	if got := runHostApply(t, d, "ls-files", "-z"); !strings.Contains(got, "log\nentry\x00") || !strings.Contains(got, names[0]+"\x00") {
		t.Fatalf("missing staged path: %q", got)
	}
	for _, name := range names {
		lastWrite(t, d, name, "changed")
	}
	for _, args := range [][]string{{"ls-files"}, {"ls-files", "-z"}, {"diff", "--name-only"}} {
		compareLast(t, d, args...)
	}
}
func TestLastIntent(t *testing.T) {
	d := setupTestRepo(t)
	// Git for Windows would add a line-ending warning to the output.
	runHostApply(t, d, "config", "core.autocrlf", "false")
	lastWrite(t, d, "plan", "pending\n")
	r, e := Exec(t.Context(), d, []string{"add", "-N", "plan"})
	if e != nil || r.ExitCode != 0 {
		t.Fatal(r, e)
	}
	compareLast(t, d, "diff")
	if err := os.Remove(filepath.Join(d, "plan")); err != nil {
		t.Fatal(err)
	}
	compareLast(t, d, "diff")
}
func TestLastRefresh(t *testing.T) {
	d := setupTestRepo(t)
	runHostApply(t, d, "config", "core.trustctime", "false")
	runHostApply(t, d, "update-index", "--refresh")
	p := filepath.Join(d, "hello.txt")
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(p, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	idx := filepath.Join(d, ".git/index")
	stamp := time.Now().Add(time.Minute).Truncate(time.Second)
	if err = os.Chtimes(idx, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	r, e := Exec(t.Context(), d, []string{"update-index", "--refresh"})
	if s, err := os.Stat(idx); e != nil || r.ExitCode != 0 || err != nil || !s.ModTime().Equal(stamp) {
		t.Errorf("unneeded refresh %v %v %v", r, e, err)
	}
}
