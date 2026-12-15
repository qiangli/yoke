package chat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// S878.2: session records, capture logs and control sockets follow BASHY_HOME.
func TestSessionFilesFollowBashyHome(t *testing.T) {
	bh, err := os.MkdirTemp("/tmp", "bh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(bh) })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_HOME", bh)
	under := func(what, p string) {
		t.Helper()
		if !strings.HasPrefix(p, bh+string(filepath.Separator)) {
			t.Fatalf("%s %s is not under BASHY_HOME %s", what, p, bh)
		}
	}
	root, err := SessionsRoot()
	if err != nil {
		t.Fatal(err)
	}
	under("sessions root", root)
	log, sink, closeLog := sessionLog("ada")
	if sink == nil {
		t.Fatal("no capture log")
	}
	closeLog()
	under("capture log", log)
	sock, err := sessionSock("ada")
	if err != nil {
		t.Fatal(err)
	}
	under("control socket", sock)
	events, err := sessionEventsPath("ada")
	if err != nil {
		t.Fatal(err)
	}
	under("events", events)
	rec, err := bashyPath("sessions", "fix", "ada")
	if err != nil {
		t.Fatal(err)
	}
	under("session record", rec)
}

func TestSessionSockTooLongNamesFix(t *testing.T) {
	t.Setenv("BASHY_HOME", filepath.Join(t.TempDir(), strings.Repeat("h", 120)))
	_, err := sessionSock("ada")
	if err == nil || !strings.Contains(err.Error(), "BASHY_HOME") {
		t.Fatalf("over-long socket path must fail naming the fix, got %v", err)
	}
}

func TestSessionFilesDefaultHome(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("BASHY_HOME", "")
	root, err := SessionsRoot()
	if err != nil || root != filepath.Join(h, ".bashy", "sessions") {
		t.Fatalf("unset BASHY_HOME moved the sessions root: %s %v", root, err)
	}
}
