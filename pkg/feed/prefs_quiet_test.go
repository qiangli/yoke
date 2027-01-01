package feed

import (
	"path/filepath"
	"testing"

	"github.com/qiangli/yoke/pkg/userprefs"
)

func TestChannelPrefsUsesUserQuietTimeWhenUnset(t *testing.T) {
	t.Setenv(userprefs.DirEnv, filepath.Join(t.TempDir(), "prefs"))
	if _, err := userprefs.Set(userprefs.SetOptions{Name: userprefs.KeyQuietTime, Value: "21:30-06:15"}); err != nil {
		t.Fatal(err)
	}
	p, err := (Channel{Name: "ch1"}).Prefs()
	if err != nil {
		t.Fatal(err)
	}
	if p.QuietStart != 21*60+30 || p.QuietEnd != 6*60+15 {
		t.Fatalf("Prefs() quiet = %d..%d, want %d..%d", p.QuietStart, p.QuietEnd, 21*60+30, 6*60+15)
	}
	// Channel's own quiet setting takes precedence over userprefs.
	own, err := (Channel{Name: "ch2", Quiet: "23:00-05:00"}).Prefs()
	if err != nil {
		t.Fatal(err)
	}
	if own.QuietStart != 23*60 || own.QuietEnd != 5*60 {
		t.Fatalf("own quiet = %d..%d, want 23:00..05:00", own.QuietStart, own.QuietEnd)
	}
}
