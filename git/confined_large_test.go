//go:build unix

package git

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	confinedChildEnv    = "YOKE_TEST_CONFINED_CHILD"
	confinedChildMemory = 300 << 20
	confinedChildTime   = 10 * time.Second
)

// TestConfinedChildHelper is the child of the measured tests below: one
// confined read in a process of its own, so its peak memory can be read.
func TestConfinedChildHelper(t *testing.T) {
	if os.Getenv(confinedChildEnv) != "1" {
		t.Skip("helper")
	}
	i := slices.Index(os.Args, "--")
	dir, _ := os.Getwd()
	res, err := Exec(context.Background(), dir, os.Args[i+1:])
	if err != nil || res == nil {
		fmt.Fprintf(os.Stderr, "child: %v\n", err)
		os.Exit(3)
	}
	os.Stdout.WriteString(res.Stdout)
	os.Stderr.WriteString(res.Stderr)
	os.Exit(res.ExitCode)
}

type confinedChildRun struct {
	stdout, stderr string
	exit           int
	peak           int64
	took           time.Duration
}

func confinedChild(t *testing.T, dir string, args ...string) confinedChildRun {
	t.Helper()
	return confinedChildAt(t, dir, dir, args...)
}

// confinedChildAt runs the read in dir, confined to the workspace root.
func confinedChildAt(t *testing.T, dir, root string, args ...string) confinedChildRun {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestConfinedChildHelper$", "--"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), confinedChildEnv+"=1", gitConfinedEnv+"="+root,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	err := cmd.Run()
	run := confinedChildRun{stdout: out.String(), stderr: errb.String(), took: time.Since(start)}
	if cmd.ProcessState == nil {
		t.Fatalf("child %v: %v", args, err)
	}
	run.exit = cmd.ProcessState.ExitCode()
	run.peak = int64(cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss)
	if runtime.GOOS != "darwin" {
		run.peak <<= 10 // kilobytes everywhere but there
	}
	return run
}

// bounded fails when the child left its limits or let crash text out.
func (r confinedChildRun) bounded(t *testing.T, form string) {
	t.Helper()
	if r.peak > confinedChildMemory || r.took > confinedChildTime {
		t.Errorf("%s: peak %d MB in %v, want under %d MB and %v", form, r.peak>>20, r.took.Round(time.Millisecond), confinedChildMemory>>20, confinedChildTime)
	}
	if all := r.stdout + r.stderr; strings.Contains(all, "goroutine ") || strings.Contains(all, "panic") || strings.Contains(all, ".go:") {
		t.Errorf("%s: crash text left the child: %.300s", form, all)
	}
	if strings.Contains(r.stderr, "--external") {
		t.Errorf("%s: names the outside engine: %s", form, r.stderr)
	}
}

// numberedLines makes about size bytes of distinct short lines.
func numberedLines(tag string, size int) []byte {
	b := make([]byte, 0, size+32)
	for i := 0; len(b) < size; i++ {
		b = append(b, tag...)
		b = strconv.AppendInt(b, int64(i), 10)
		b = append(b, '\n')
	}
	return b
}

func writeTestFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
		t.Fatal(err)
	}
}

// TestConfinedLargeFileChild is the measured regression: a file of at most
// 60 MB changes next to a small one. Every admitted way to look at it stays
// under 300 MB and 10 seconds in the child, says the one line for the large
// file and still shows the small one. Loose objects first, then packed.
func TestConfinedLargeFileChild(t *testing.T) {
	needHostGit(t)
	if testing.Short() {
		t.Skip("builds a 50 MB fixture")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const size = 50 << 20 // well under the 60 MB the order allows
	hostGit(t, dir, "init", "-q", "-b", "main")
	if err := os.Mkdir(filepath.Join(dir, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	first := numberedLines("first ", size)
	for i, tag := range []string{"first ", "second "} {
		// The second version keeps most lines, so the pack stores a delta.
		writeTestFile(t, dir, "data/big.txt", append([]byte(tag+"version\n"), first[i<<10:]...))
		writeTestFile(t, dir, "other.txt", []byte(tag+"small\n"))
		hostGit(t, dir, "add", "data/big.txt", "other.txt")
		hostGit(t, dir, "commit", "-q", "-m", fmt.Sprintf("change %d", i+1))
	}
	writeTestFile(t, dir, "data/big.txt", numberedLines("third ", size))
	writeTestFile(t, dir, "other.txt", []byte("third small\n"))

	// What stands for the large file: its one line in a patch or a print,
	// its two sizes where git counts lines, only its name in a list.
	const (
		notice = "data/big.txt: too large to show from away (5"
		sizes  = " data/big.txt | Bin "
		dashes = "-\t-\tdata/big.txt\n"
		named  = "data/big.txt"
	)
	type form struct {
		args  []string
		large string
		other string
	}
	history := []form{
		{[]string{"show", "HEAD:data/big.txt"}, notice, ""},
		{[]string{"show"}, notice, "+second small"},
		{[]string{"show", "--stat"}, sizes, "other.txt"},
		{[]string{"show", "--numstat"}, dashes, "other.txt"},
		{[]string{"show", "--name-status"}, named, "other.txt"},
		{[]string{"diff", "HEAD~1", "HEAD"}, notice, "+second small"},
		{[]string{"diff", "--stat", "HEAD~1", "HEAD"}, sizes, "other.txt"},
		{[]string{"log", "--oneline"}, "", "change 2"},
	}
	worktree := []form{
		{[]string{"diff"}, notice, "+third small"},
		{[]string{"diff", "HEAD"}, notice, "+third small"},
		{[]string{"diff", "HEAD~1"}, notice, "+third small"},
		{[]string{"diff", "--stat"}, sizes, "other.txt"},
		{[]string{"diff", "--numstat"}, dashes, "other.txt"},
		{[]string{"diff", "--shortstat"}, "", "2 files changed, 1 insertion(+), 1 deletion(-)"},
		{[]string{"diff", "-w"}, notice, "+third small"},
		{[]string{"diff", "--check"}, "", ""},
		{[]string{"diff", "--name-only"}, named, "other.txt"},
		{[]string{"diff", "--name-status"}, named, "other.txt"},
		{[]string{"diff", "--", "data/big.txt"}, notice, ""},
		{[]string{"status"}, named, "other.txt"},
		{[]string{"status", "--short"}, named, "other.txt"},
	}
	staged := []form{
		{[]string{"diff", "--cached"}, notice, "+third small"},
		{[]string{"diff", "--cached", "--stat"}, sizes, "other.txt"},
		{[]string{"diff", "--cached", "--name-only"}, named, "other.txt"},
		{[]string{"show", ":data/big.txt"}, notice, ""},
		{[]string{"status"}, named, "other.txt"},
	}
	check := func(stage string, forms []form) {
		for _, f := range forms {
			name := stage + " " + strings.Join(f.args, " ")
			run := confinedChild(t, dir, f.args...)
			run.bounded(t, name)
			if run.exit != 0 {
				t.Errorf("%s: exit %d: %.200s", name, run.exit, run.stderr)
			}
			if !strings.Contains(run.stdout, f.large) {
				t.Errorf("%s: %q missing from %.300q", name, f.large, run.stdout)
			}
			if !strings.Contains(run.stdout, f.other) {
				t.Errorf("%s: %q missing from %.200q", name, f.other, run.stdout)
			}
			t.Logf("%-40s peak %3d MB in %v", name, run.peak>>20, run.took.Round(time.Millisecond))
			if len(run.stdout) > 1<<20 {
				t.Errorf("%s: %d bytes of answer", name, len(run.stdout))
			}
		}
	}
	check("loose", history)
	check("loose", worktree)
	hostGit(t, dir, "add", "data/big.txt", "other.txt")
	check("loose", staged)
	hostGit(t, dir, "reset", "-q")
	hostGit(t, dir, "gc", "-q")
	packs, _ := filepath.Glob(filepath.Join(dir, ".git", "objects", "pack", "*.idx"))
	if loose, _ := filepath.Glob(filepath.Join(dir, ".git", "objects", "??")); len(packs) == 0 || len(loose) != 0 {
		t.Fatalf("fixture was not packed: %v %v", packs, loose)
	}
	delta := false // a delta's row ends with its depth and its base
	for _, row := range strings.Split(hostGit(t, dir, append([]string{"verify-pack", "-v"}, packs...)...), "\n") {
		delta = delta || strings.Contains(row, " blob ") && len(strings.Fields(row)) == 7
	}
	if !delta {
		t.Fatal("fixture pack holds no blob delta")
	}
	check("packed", history)
	check("packed", worktree[:3])
}

// TestConfinedManyLinesChild holds the second bound: content that is small
// in bytes and still too much to compare or to send. A file of very many
// lines gets its one line, files beyond what one answer loads are counted in
// a closing sentence, and what fits is shown.
func TestConfinedManyLinesChild(t *testing.T) {
	needHostGit(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wide := func(tag string) []byte { // 3 MB in lines of 1000 bytes
		return bytes.Repeat([]byte(tag+strings.Repeat("w", 999-len(tag))+"\n"), 3<<10)
	}
	write := func(tag string) {
		for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
			writeTestFile(t, dir, name, wide(tag))
		}
		writeTestFile(t, dir, "lines.txt", numberedLines(tag, 400<<10))
		writeTestFile(t, dir, "other.txt", []byte(tag+"small\n"))
	}
	hostGit(t, dir, "init", "-q", "-b", "main")
	for _, tag := range []string{"first ", "second "} {
		write(tag)
		hostGit(t, dir, "add", ".")
		hostGit(t, dir, "commit", "-q", "-m", tag+"change")
	}
	write("third ")
	const closing = "2 more changed files are left out: the answer would be too long from away. List them with --name-only, then ask for one after --.\n"
	for _, args := range [][]string{{"diff"}, {"show"}, {"diff", "--cached", "HEAD~1"}, {"diff", "HEAD~1", "HEAD"}} {
		name := strings.Join(args, " ")
		run := confinedChild(t, dir, args...)
		run.bounded(t, name)
		t.Logf("%-20s peak %3d MB in %v", name, run.peak>>20, run.took.Round(time.Millisecond))
		at := strings.Index(run.stdout, "lines.txt: too many lines to show from away (")
		patch := strings.Index(run.stdout, "diff --git a/a.txt b/a.txt\n")
		if run.exit != 0 || at < 0 || patch < at || !strings.Contains(run.stdout, " small\n+") || !strings.HasSuffix(run.stdout, closing) {
			t.Errorf("%s: exit %d, %d bytes: %.300q ... %.300q", name, run.exit, len(run.stdout), run.stdout, run.stdout[max(0, len(run.stdout)-300):])
		}
		for _, absent := range []string{"diff --git a/b.txt", "diff --git a/c.txt", "diff --git a/lines.txt"} {
			if strings.Contains(run.stdout, absent) {
				t.Errorf("%s: shows %s", name, absent)
			}
		}
	}
	// Asked for alone, a file that was left out is shown.
	if run := confinedChild(t, dir, "diff", "--", "c.txt"); !strings.Contains(run.stdout, "diff --git a/c.txt b/c.txt\n") || strings.Contains(run.stdout, "left out") {
		t.Errorf("diff -- c.txt: %.300q", run.stdout)
	}
	for _, args := range [][]string{{"diff", "--stat"}, {"show", "--stat"}, {"diff", "--numstat"}} {
		name := strings.Join(args, " ")
		run := confinedChild(t, dir, args...)
		run.bounded(t, name)
		if run.exit != 0 || !strings.Contains(run.stdout, "lines.txt") || !strings.Contains(run.stdout, "c.txt") || !strings.Contains(run.stdout, "other.txt") || strings.Contains(run.stdout, "left out") {
			t.Errorf("%s: exit %d: %.400q", name, run.exit, run.stdout)
		}
	}
}

// TestConfinedSharedObjectsChild reads through a clone that borrows its
// objects from a repository in the same workspace: the size of a borrowed
// blob is found there too, and the guard holds.
func TestConfinedSharedObjectsChild(t *testing.T) {
	needHostGit(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "src")
	if err := os.Mkdir(src, 0700); err != nil {
		t.Fatal(err)
	}
	hostGit(t, src, "init", "-q", "-b", "main")
	for _, tag := range []string{"first ", "second "} {
		writeTestFile(t, src, "big.txt", numberedLines(tag, 9<<20))
		writeTestFile(t, src, "other.txt", []byte(tag+"small\n"))
		hostGit(t, src, "add", ".")
		hostGit(t, src, "commit", "-q", "-m", tag+"change")
	}
	hostGit(t, root, "clone", "-q", "--shared", "src", "dst")
	for _, args := range [][]string{{"show"}, {"show", "HEAD:big.txt"}, {"diff", "HEAD~1"}} {
		name := strings.Join(args, " ")
		run := confinedChildAt(t, filepath.Join(root, "dst"), root, args...)
		run.bounded(t, name)
		if run.exit != 0 || !strings.Contains(run.stdout, "big.txt: too large to show from away (") || len(args) == 1 && !strings.Contains(run.stdout, "+second small") {
			t.Errorf("%s: exit %d: %.300q %.200q", name, run.exit, run.stdout, run.stderr)
		}
	}
}
