package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/userprefs"
)

func TestAgentStillStartsWithShortNoticeOnUnreadablePrefs(t *testing.T) {
	pinACPCatalog(t)
	t.Setenv(agentlaunch.ACPEnv, "1")
	t.Setenv("TZ", "UTC")
	t.Setenv("LANG", "en_US.UTF-8")

	prefsDir := filepath.Join(t.TempDir(), "prefs")
	t.Setenv(userprefs.DirEnv, prefsDir)
	person, err := userprefs.HostPerson()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(prefsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Write a corrupt record file matching userprefs's per-person path.
	sum := sha256.Sum256([]byte(person))
	prefix := strings.ToLower(person)
	if len(prefix) > 24 {
		prefix = prefix[:24]
	}
	recordPath := filepath.Join(prefsDir, prefix+"-"+hex.EncodeToString(sum[:8])+".json")
	if err := os.WriteFile(recordPath, []byte("{corrupt prefs"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var streamed strings.Builder
	s, err := Start(ctx, "fakeacp", SessionOptions{
		Prompt: "hello",
		Cwd:    t.TempDir(),
		Stream: &streamed,
	})
	if err != nil {
		t.Fatalf("Start with unreadable prefs failed: %v", err)
	}
	defer s.Close()

	if err := s.WaitIdle(ctx, 30*time.Second); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	got := streamed.String()
	if !strings.Contains(got, userprefs.UnreadableNotice) {
		t.Fatalf("agent start did not include short unreadable notice:\n%s", got)
	}
	if !strings.Contains(got, "time_zone=UTC (assumed)") {
		t.Fatalf("agent start missing assumed defaults fallback:\n%s", got)
	}
}
