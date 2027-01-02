//go:build !windows

package social

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/feed/gitstore"
)

// An agent known only by its instance id is still an agent: it does not pass
// the delay of a failed host.
func TestVerifyInstanceOnlyAgentDoesNotPassTheDelay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", filepath.Join(home, "bh"))
	for _, key := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_PRINCIPAL"} {
		t.Setenv(key, "")
	}
	t.Setenv("BASHY_INSTANCE", "0190c3f0-1111-7222-8333-444455556666")
	log, fake := filepath.Join(home, "net.log"), filepath.Join(home, "fakegit")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho x >>'"+log+"'\nexit 128\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	prev := gitstore.Bin
	gitstore.Bin = func() string { return fake }
	t.Cleanup(func() { gitstore.Bin = prev })
	dir := filepath.Join(home, ".bashy", "git-sync")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"failures":1,"next":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	name := fmt.Sprintf("%x.json", sha256.Sum256([]byte("git.example.invalid")))
	if err := os.WriteFile(filepath.Join(dir, name), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	var asJSON, dryRun bool
	cmd := newCircleStorageCmd(nil, nil, &asJSON, &dryRun)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"verify", "--address", "https://git.example.invalid/o/r.git"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "only a person can try sooner") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("git ran")
	}
}
