package ask

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreFollowsBashyHome(t *testing.T) {
	isolateNeeds(t)
	home := os.Getenv("HOME")
	t.Setenv(DirEnv, "")
	t.Setenv("BASHY_HOME", "")
	t.Setenv("XDG_RUNTIME_DIR", "")

	// Without BASHY_HOME nothing changes.
	if got, want := Dir(), filepath.Join(home, ".bashy", "ask"); got != want {
		t.Fatalf("Dir() = %q, want %q", got, want)
	}
	run := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", run)
	if got, want := Dir(), filepath.Join(run, "bashy", "ask"); got != want {
		t.Fatalf("Dir() = %q, want %q", got, want)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	old := raise(t, "--kind", "decision", "--title", "asked before", "--option", "yes")
	done := raise(t, "--kind", "decision", "--title", "answered before", "--option", "yes")
	if _, _, err := runApprove(t, "allow", done, "--option", "yes"); err != nil {
		t.Fatal(err)
	}
	if _, errOut, err := runApprove(t, "list"); err != nil || strings.Contains(errOut, "BASHY_HOME") {
		t.Fatalf("a caller without BASHY_HOME is told about another folder: %q %v", errOut, err)
	}

	// The usual folder, set by name, is the same store.
	t.Setenv("BASHY_HOME", filepath.Join(home, ".bashy"))
	if out, errOut, err := runApprove(t, "list"); err != nil || errOut != "" || !strings.Contains(out, "asked before") {
		t.Fatalf("the usual folder by name: %q %q %v", out, errOut, err)
	}

	// Another BASHY_HOME is another store: the old request is named by its
	// folder, and cannot be seen or answered from here.
	own := t.TempDir()
	t.Setenv("BASHY_HOME", own)
	if got, want := Dir(), filepath.Join(own, "ask"); got != want {
		t.Fatalf("Dir() = %q, want %q", got, want)
	}
	out, errOut, err := runApprove(t, "list", "--json")
	if err != nil || strings.Contains(out, old) || strings.Count(errOut, "\n") != 1 ||
		!strings.Contains(errOut, "1 open") || !strings.Contains(errOut, DirEnv+"="+shellQuote(filepath.Join(home, ".bashy", "ask"))+" bashy approve list") {
		t.Fatalf("list = %q, note = %q, err = %v", out, errOut, err)
	}
	if _, _, err := runApprove(t, "allow", old, "--option", "yes"); err == nil {
		t.Fatal("a request of another store was answered")
	}

	// A service without XDG_RUNTIME_DIR and a shell with it see one list.
	id := raise(t, "--kind", "decision", "--title", "asked now", "--option", "yes")
	t.Setenv("XDG_RUNTIME_DIR", run)
	if out, _, err := runApprove(t, "list"); err != nil || !strings.Contains(out, shortID(id)) {
		t.Fatalf("the other caller's list = %q, %v", out, err)
	}

	// Nothing open there any more: the note is gone.
	t.Setenv("XDG_RUNTIME_DIR", "")
	if note := leftBehind(time.Now()); note == "" {
		t.Fatal("no note while a request is still open")
	}
	t.Setenv("BASHY_HOME", "")
	if _, _, err := runApprove(t, "deny", old); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_HOME", own)
	if note := leftBehind(time.Now()); note != "" {
		t.Fatalf("note = %q after the last answer", note)
	}
}
