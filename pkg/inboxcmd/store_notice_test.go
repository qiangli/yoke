//go:build !windows

package inboxcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/feed/gitstore"
	"github.com/qiangli/yoke/pkg/meet"
)

// A store that never synced: inbox --json keeps stdout as it was and writes one
// structured line to stderr, with none of git's own output in it.
func TestInboxJSONReportsAStoreThatIsNotInSync(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", filepath.Join(home, "bh"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("BASHY_MEET_DIR", filepath.Join(home, "meet"))
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Chdir(t.TempDir())
	fake := filepath.Join(home, "fakegit")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\ncase \" $* \" in *\" clone \"*|*\" fetch \"*) echo 'fatal: token=s3cret' >&2; exit 128 ;; esac\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	prev := gitstore.Bin
	gitstore.Bin = func() string { return fake }
	t.Cleanup(func() { gitstore.Bin = prev })
	const remote = "https://git.example.invalid/o/r.git"
	dir := filepath.Join(os.Getenv("BASHY_MEET_DIR"), "shared-fixture")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := json.Marshal(meet.State{ID: "shared-fixture", Room: 1, Shared: true, Board: true, Storage: remote,
		Topic: "Fixture", Status: "open", Created: time.Now(), Cwd: t.TempDir(), Out: meet.OutStore})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	read := func(jsonOut bool) (string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		poll := defaultInboxPollRuntime(false)
		if err := runUnifiedInboxWithOptions(context.Background(), &stdout, &stderr, "reader-fixture", 0, 0, true, jsonOut, false, 0, poll); err != nil {
			t.Fatal(err, stderr.String())
		}
		return stdout.String(), stderr.String()
	}
	if _, text := read(false); strings.Contains(text, "bashy-store-notice-v1 ") {
		t.Fatalf("a text read wrote the structured line: %q", text)
	}
	stdout, stderr := read(true)
	if strings.Contains(stdout, "notice") || strings.Contains(stdout, remote) {
		t.Fatalf("stdout changed: %q", stdout)
	}
	var lines []string
	for _, line := range strings.Split(stderr, "\n") {
		if rest, ok := strings.CutPrefix(line, "bashy-store-notice-v1 "); ok {
			lines = append(lines, rest)
		}
	}
	if len(lines) != 1 || lines[0] != `{"store":"`+remote+`"}` {
		t.Fatalf("notice lines = %q, stderr = %q", lines, stderr)
	}
	if path := os.Getenv("BASHY_TEST_PRODUCER_OUT"); path != "" {
		if err := os.WriteFile(path, []byte(stderr), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
