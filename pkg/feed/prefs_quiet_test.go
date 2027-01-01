package feed

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/userprefs"
)

func TestChannelPrefsUsesUserQuietTimeWhenUnset(t *testing.T) {
	t.Setenv(userprefs.DirEnv, filepath.Join(t.TempDir(), "prefs"))
	owner, err := userprefs.HostPerson()
	if err != nil {
		t.Fatal(err)
	}

	// With only assumed quiet_time, feed keeps DefaultDeliveryPrefs().
	def := DefaultDeliveryPrefs()
	base, err := (Channel{Name: "ch0"}).Prefs()
	if err != nil {
		t.Fatal(err)
	}
	if base.QuietStart != def.QuietStart || base.QuietEnd != def.QuietEnd {
		t.Fatalf("unset quiet = %d..%d, want default %d..%d", base.QuietStart, base.QuietEnd, def.QuietStart, def.QuietEnd)
	}

	if _, err := userprefs.Set(userprefs.SetOptions{Name: userprefs.KeyQuietTime, Value: "21:30-06:15", CallerHuman: owner}); err != nil {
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

func TestFeedQuietTimeTable(t *testing.T) {
	t.Setenv("TZ", "UTC")
	owner, err := userprefs.HostPerson()
	if err != nil {
		t.Fatal(err)
	}
	item := []Candidate{{ID: "p1", Author: "alice", Headline: "post", Link: "https://example.test/1", Created: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}

	cases := []struct {
		name      string
		tz        string
		quiet     string
		nowUTC    time.Time
		wantQuiet bool
	}{
		{"(a) quiet in saved NY zone, awake in UTC", "America/New_York", "22:00-07:00", time.Date(2027, 1, 5, 11, 30, 0, 0, time.UTC), true},
		{"(a) awake in saved NY zone, quiet in UTC", "America/New_York", "22:00-07:00", time.Date(2027, 1, 5, 23, 30, 0, 0, time.UTC), false},
		{"(b) excluded Wednesday evening", "America/New_York", "Mon,Tue 22:00-07:00", time.Date(2027, 1, 7, 4, 0, 0, 0, time.UTC), false},
		{"(c) Fri 23:00 NY with Mon-Fri", "America/New_York", "Mon-Fri 22:00-07:00", time.Date(2027, 1, 9, 4, 0, 0, 0, time.UTC), true},
		{"(c) Sat 03:00 NY with Mon-Fri", "America/New_York", "Mon-Fri 22:00-07:00", time.Date(2027, 1, 9, 8, 0, 0, 0, time.UTC), true},
		{"(c) Sat 23:00 NY with Mon-Fri", "America/New_York", "Mon-Fri 22:00-07:00", time.Date(2027, 1, 10, 4, 0, 0, 0, time.UTC), false},
		{"(c) Sun 03:00 NY with Mon-Fri", "America/New_York", "Mon-Fri 22:00-07:00", time.Date(2027, 1, 10, 8, 0, 0, 0, time.UTC), false},
		{"(d) quiet off", "America/New_York", "off", time.Date(2027, 1, 6, 4, 30, 0, 0, time.UTC), false},
		{"(e) no setting keeps 22-07 feed default", "", "", time.Date(2027, 1, 5, 23, 30, 0, 0, time.UTC), true},
		{"dst spring forward no panic", "America/New_York", "Mon-Fri 22:00-07:00", time.Date(2026, 3, 8, 7, 30, 0, 0, time.UTC), false},
		{"dst fall back no panic", "America/New_York", "Mon-Fri 22:00-07:00", time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(userprefs.DirEnv, filepath.Join(t.TempDir(), "prefs"))
			if tc.tz != "" {
				if _, err := userprefs.Set(userprefs.SetOptions{Name: userprefs.KeyTimeZone, Value: tc.tz, CallerHuman: owner}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.quiet != "" {
				if _, err := userprefs.Set(userprefs.SetOptions{Name: userprefs.KeyQuietTime, Value: tc.quiet, CallerHuman: owner}); err != nil {
					t.Fatal(err)
				}
			}
			p, err := (Channel{Name: "ch"}).Prefs()
			if err != nil {
				t.Fatal(err)
			}
			_, sent := PlanDelivery(tc.nowUTC, time.Time{}, item, nil, p, "")
			gotQuiet := !sent
			if gotQuiet != tc.wantQuiet {
				t.Fatalf("feed quiet=%v, want %v (now=%s)", gotQuiet, tc.wantQuiet, tc.nowUTC)
			}
		})
	}
}
