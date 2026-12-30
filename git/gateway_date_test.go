package git

import (
	"testing"
	"time"
)

func TestGatewayRelativeDates(t *testing.T) {
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	for s, want := range map[string]time.Time{"midnight": midnight, "today": now, "yesterday": now.AddDate(0, 0, -1), "3 days ago": now.AddDate(0, 0, -3)} {
		got, err := parseGitDate(s)
		if err != nil || got.Sub(want) > time.Second || want.Sub(got) > time.Second {
			t.Errorf("%s: %v %v", s, got, err)
		}
	}
}
