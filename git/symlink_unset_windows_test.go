package git

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUnsetSymlinksMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q")
	hostGit(t, dir, "config", "--unset-all", "core.symlinks")
	write(t, dir, "target", "contents")
	replaceWithSymlink(t, filepath.Join(dir, "link"), "target")
	hostGit(t, dir, "add", "link")
	hostIndex := hostGit(t, dir, "ls-files", "-s", "link")
	hostGit(t, dir, "rm", "--cached", "-q", "link")
	res, err := Exec(context.Background(), dir, []string{"add", "link"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("our add: %+v %v", res, err)
	}
	ourIndex := hostGit(t, dir, "ls-files", "-s", "link")
	t.Logf("ADD host=%q ours=%q", hostIndex, ourIndex)
	hostGit(t, dir, "commit", "-qm", "link")
	hostStatus := hostGit(t, dir, "status", "--porcelain")
	res, err = Exec(context.Background(), dir, []string{"status", "--porcelain"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("our status: %+v %v", res, err)
	}
	ourStatus := res.Stdout
	t.Logf("STATUS host=%q ours=%q exit=%d", hostStatus, ourStatus, res.ExitCode)
	if err = os.Remove(filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	hostGit(t, dir, "checkout", "--", "link")
	hi, err := os.Lstat(filepath.Join(dir, "link"))
	if err != nil {
		t.Fatal(err)
	}
	hostData, err := os.ReadFile(filepath.Join(dir, "link"))
	if err != nil {
		t.Fatal(err)
	}
	ht, he := os.Readlink(filepath.Join(dir, "link"))
	if err = os.Remove(filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	res, err = Exec(context.Background(), dir, []string{"checkout", "--", "link"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("our checkout: %+v %v", res, err)
	}
	oi, err := os.Lstat(filepath.Join(dir, "link"))
	if err != nil {
		t.Fatal(err)
	}
	ourData, err := os.ReadFile(filepath.Join(dir, "link"))
	if err != nil {
		t.Fatal(err)
	}
	ot, oe := os.Readlink(filepath.Join(dir, "link"))
	t.Logf("CHECKOUT host mode=%v content=%q ours mode=%v content=%q", hi.Mode(), hostData, oi.Mode(), ourData)
	if hostIndex != ourIndex || hostStatus != ourStatus || hi.Mode() != oi.Mode() || !bytes.Equal(hostData, ourData) || ht != ot || (he == nil) != (oe == nil) {
		t.Error("behavior differs")
	}
}

func TestWindowsDiffFilesStatMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q")
	write(t, dir, "file", "initial\n")
	hostGit(t, dir, "add", "file")
	hostGit(t, dir, "commit", "-qm", "initial")
	check := func(phase string) {
		t.Helper()
		want := hostGit(t, dir, "diff-files", "--name-only")
		got, err := Exec(context.Background(), dir, []string{"diff-files", "--name-only"})
		if err != nil || got.ExitCode != 0 || got.Stdout != want {
			t.Errorf("%s: got %+v %v, host %q", phase, got, err, want)
		}
	}
	check("clean")
	info, err := os.Stat(filepath.Join(dir, "file"))
	if err != nil {
		t.Fatal(err)
	}
	near := info.ModTime().Add(100 * time.Nanosecond)
	if err := os.Chtimes(filepath.Join(dir, "file"), near, near); err != nil {
		t.Fatal(err)
	}
	check("subsecond touch")
	future := info.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(filepath.Join(dir, "file"), future, future); err != nil {
		t.Fatal(err)
	}
	check("touched")
	write(t, dir, "file", "changed\n")
	check("changed")
}
