package weave

import (
	"strings"
	"testing"
	"time"
)

func TestSeatReminder(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	card := func() *weaveStory {
		return &weaveStory{ID: 7, Title: "Ship it", Column: "doing", PrimaryGoal: "one goal",
			Lease:      &weaveStoryLease{Holder: "codex-a", Instance: "i-1"},
			Reviewer:   "claude-sup",
			Continuity: "carry on with the tests",
			Boxes:      []weaveStoryBox{{StartedAt: now.Add(-time.Hour), Cutoff: now.Add(90 * time.Minute)}},
			Directives: []SprintDirective{{ID: "d1", Text: "Never push to main yourself.", By: "operator"}, {ID: "d2", Text: "Ask before spending money.", By: "operator"}}}
	}
	show := func(s *weaveStory, name, instance string) string {
		return seatReminder([]*weaveStory{s}, name, instance, now)
	}

	got := show(card(), "codex-a", "i-1")
	for _, want := range []string{"manager of sprint #7", "one goal", "1h30m0s left", "Never push to main yourself.", "Ask before spending money.", "information, not a rule", "carry on with the tests", "bashy sprint show 7"} {
		if !strings.Contains(got, want) {
			t.Errorf("manager reminder misses %q:\n%s", want, got)
		}
	}
	if got := show(card(), "claude-sup", ""); !strings.Contains(got, "supervisor of sprint #7") || !strings.Contains(got, "Never push to main yourself.") {
		t.Errorf("supervisor reminder: %q", got)
	}
	if got := show(card(), "stranger", "i-9"); got != "" {
		t.Errorf("no seat must stay silent: %q", got)
	}
	if got := show(card(), "codex-a", "i-2"); got != "" {
		t.Errorf("another conversation of the same name must stay silent: %q", got)
	}
	done := card()
	done.Column = "done"
	if got := show(done, "codex-a", "i-1"); got != "" {
		t.Errorf("a closed sprint has no seat: %q", got)
	}
	removed := card()
	removed.Directives = removed.Directives[1:]
	if got := show(removed, "codex-a", "i-1"); strings.Contains(got, "Never push") || !strings.Contains(got, "Ask before") {
		t.Errorf("a removed directive came back: %q", got)
	}
	late := card()
	late.Boxes[0].Cutoff = now.Add(-time.Minute)
	if got := show(late, "codex-a", "i-1"); !strings.Contains(got, "PASSED") {
		t.Errorf("a passed deadline is not named: %q", got)
	}
	long := card()
	long.Directives[0].Text = strings.Repeat("rule ", 1500)
	long.Continuity = strings.Repeat("é", 5000)
	got = show(long, "codex-a", "i-1")
	if len(got) > SeatReminderLimit || !strings.Contains(got, "RULES NOT SHOWN, too long: d1.") || !strings.Contains(got, "Ask before spending money.") {
		t.Errorf("a rule that does not fit must be named (%d bytes): %q", len(got), got[:min(len(got), 400)])
	}
}
