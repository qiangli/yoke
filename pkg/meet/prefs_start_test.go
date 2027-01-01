package meet

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/userprefs"
)

func TestAssistantPromptIncludesUserPrefs(t *testing.T) {
	todayFixture(t)
	t.Setenv(userprefs.DirEnv, filepath.Join(t.TempDir(), "prefs"))
	t.Setenv("TZ", "UTC")
	if _, err := userprefs.Set(userprefs.SetOptions{Name: "reports", Value: "as a table"}); err != nil {
		t.Fatal(err)
	}
	dm, err := ensureRelayDM("assistant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := appendRelayDMRoomEvent(dm.room, dm.Agent, relayDMEvent{
		request: "req-1",
		Speaker: "owner",
		Role:    "user",
		Text:    "hello",
		Status:  "ok",
		TS:      nowFn(),
	}); err != nil {
		t.Fatal(err)
	}
	prompt, err := dm.promptAt("req-1", "hello")()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{userprefs.StartMarker, "time_zone=UTC (assumed)", "reports"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("assistant prompt missing %q:\n%s", want, prompt)
		}
	}
}
