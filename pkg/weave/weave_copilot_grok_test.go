package weave

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestWeaveCopilotGrokWorkers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fixture scripts")
	}
	root := setupIsolationFixture(t)
	t.Chdir(root)
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, code := runWeave(t, args...)
		if code != 0 {
			t.Fatalf("weave %v: %d: %s", args, code, out)
		}
		return out
	}
	for i, tool := range []string{"copilot", "grok"} {
		path := filepath.Join(dir, tool)
		script := `#!/bin/sh
set -eu
name=$(basename "$0")
case "$*" in *"contribution from $name"*) ;; *) exit 9;; esac
echo "$name" > "$name.txt"
git add "$name.txt"
git commit -qm "$name contribution"
`
		if err := os.WriteFile(path, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("BASHY_TOOL_BINARY_"+strings.ToUpper(tool), path)
		id := strconv.Itoa(i + 1)
		run("add", "contribution from "+tool, "--verify", "test -s "+tool+".txt", "--json")
		run("start", "--issue", id, "--pty", "never", "--json", "--", tool+":fixture")
		run("pull", id, "--json")
	}
	for _, name := range []string{"copilot", "grok"} {
		if b, err := os.ReadFile(filepath.Join(root, name+".txt")); err != nil || strings.TrimSpace(string(b)) != name {
			t.Fatalf("missing merged %s contribution: %s, %v", name, b, err)
		}
	}
}
