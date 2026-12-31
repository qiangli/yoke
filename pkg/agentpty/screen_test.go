package agentpty

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// claudeCountdown is made-up text in the layout Claude Code 2.1.355 paints for
// a command it wants a person to allow: cursor moves only, then one changed
// digit a second until it blocks the request itself.
func claudeCountdown(command string, seconds int) string {
	var b strings.Builder
	b.WriteString("\x1b[2J\x1b[H")
	for _, row := range []string{
		"\x1b[2m│\x1b[22m " + command, "",
		"\x1b[1CDangerous rm operation on a made-up path",
		"\x1b[1C\x1b[38;2;255;193;7m⚠ Claude Code will automatically block this request in 1:59, to avoid",
		"\x1b[1Cholding up an unattended session\x1b[39m", "",
		"\x1b[1CDo\x1b[5Gyou\x1b[9Gwant\x1b[14Gto\x1b[17Gproceed?",
		" \x1b[38;2;177;185;249m❯\x1b[39m 1. Yes\x1b[K",
		"  \x1b[4G2. No",
		"\x1b[1C↑ 5 more lines",
	} {
		b.WriteString(row + "\r\x1b[1B")
	}
	b.WriteString("\x1b[1Ctab to amend · esc to cancel\x1b[K\x1b[24;1H")
	for left := 118; left > 118-seconds; left-- {
		fmt.Fprintf(&b, "\x1b[H\r\x1b[57C\x1b[3B\x1b[38;2;255;193;7m%d:%02d\x1b[39m\x1b[24;1H", left/60, left%60)
	}
	return b.String()
}

// The question is found while its countdown runs, and the screen counts as
// standing still, or the alarm never comes before the request is blocked.
func TestWaitFoundWhileACountdownRuns(t *testing.T) {
	key := ""
	for _, seconds := range []int{1, 10, 70, 110} {
		screen := WaitScreen(claudeCountdown("rm -r $EXAMPLE/*", seconds), 80, 24)
		p, ok := ParseWait(screen)
		if !ok || p.Kind != WaitKindPermission || p.Question != "Do you want to proceed?" {
			t.Fatalf("after %d s: %+v, %v\n%s", seconds, p, ok, screen)
		}
		k := WaitScreenKey(screen)
		if key != "" && k != key {
			t.Errorf("after %d s the countdown made the screen look like another one", seconds)
		}
		key = k
	}
	if k := WaitScreenKey(WaitScreen(claudeCountdown("rm -r $OTHER/*", 1), 80, 24)); k != key {
		return // another request is another screen
	}
	t.Error("two different requests have the same key")
}

// A command with a time in it is still another request, and a secret in the
// question stays out of the entry.
func TestWaitTellsRequestsApartAndHidesSecrets(t *testing.T) {
	a := WaitScreen(claudeCountdown("run --at 12:30", 5), 80, 24)
	b := WaitScreen(claudeCountdown("run --at 13:45", 5), 80, 24)
	if WaitScreenKey(a) == WaitScreenKey(b) {
		t.Error("two requests that differ in a time have the same key")
	}
	p, ok := ParseWait("Do you want to run sk-" + strings.Repeat("a1B2", 10) + "?\n❯ 1. Yes\n  2. No\n")
	if !ok || strings.Contains(p.Question, "sk-") {
		t.Errorf("a key without a footer below: %+v, %v", p, ok)
	}
	for _, after := range []string{"Request denied", "Request cancelled"} {
		if p, ok := ParseWait("Do you want to create a.txt?\n❯ 1. Yes\n  2. No\n" + after + "\n"); ok && p.Permission {
			t.Errorf("an answered question still waits: %+v", p)
		}
	}
	if p, ok := ParseWait(WaitScreen("Do you want to create a.txt?\x1b[K\r\n❯ 1. Yes\r\n  2. No\r\nEsc to cancel\x1b[1G", 80, 24)); !ok || p.Question != "Do you want to create a.txt?" {
		t.Errorf("text before the first sequence is lost: %+v, %v", p, ok)
	}
	for _, q := range []string{"Do you want to send token ABC123?", "Do you want to use " + "sk-" + strings.Repeat("a1B2", 10) + "?"} {
		p, ok := ParseWait(q + "\n❯ 1. Yes\n  2. No\nEsc to cancel\n")
		if !ok || p.Kind != WaitKindPermission || p.Question != "A permission question is waiting" {
			t.Errorf("%q: %+v, %v", q, p, ok)
		}
	}
}

// Painting with relative moves counts too, before the first absolute one.
func TestWaitScreenKeepsRelativePainting(t *testing.T) {
	raw := "\x1b[2KDo you want to proceed?\r\n❯ 1. Yes\r\n  2. No\r\nEsc to cancel\r\x1b[1A\x1b[1B\x1b[1;70H1:58"
	if p, ok := ParseWait(WaitScreen(raw, 80, 24)); !ok || p.Kind != WaitKindPermission {
		t.Errorf("%+v, %v\n%s", p, ok, WaitScreen(raw, 80, 24))
	}
}

// An agent prints what it likes; drawing it stays cheap.
func TestWaitScreenCostIsBounded(t *testing.T) {
	for _, seq := range []string{"\x1b[2J", "\x1b[200S", "x\x1b[2J", "\x1b[1;1H\x1b[200L", "\x1b[r\x1b[T"} {
		start := time.Now()
		WaitScreen(strings.Repeat(seq, (256<<10)/len(seq)), 500, 200)
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%q took %v", seq, d)
		}
	}
}

// A tail may start inside a sequence, and an answered question is painted over.
func TestWaitScreenDrawsWhatIsSeen(t *testing.T) {
	full := claudeCountdown("rm -r $EXAMPLE/*", 5)
	still := strings.Repeat("\x1b[H\x1b[24;1H", waitTailCap/9)
	cut := WaitScreen("7C\x1b[15B8\x1b[39m"+still+strings.TrimPrefix(full, "\x1b[2J"), 80, 24)
	if cut != WaitScreen(full, 80, 24) {
		t.Errorf("a cut-off start left marks:\n%s", cut)
	}
	done := WaitScreen(full+"\x1b[4;1H\x1b[JNot run\x1b[23;1H❯ ", 80, 24)
	if p, ok := ParseWait(done); ok {
		t.Errorf("an answered question still waits: %+v\n%s", p, done)
	}
	for name, tc := range map[string][3]string{
		"plain output is unchanged": {"one\r\ntwo", "one\r\ntwo"},
		"scrolls at the bottom":     {"\x1b[3;1Ha\r\nb\r\nc", "a\nb\nc"},
		"scrolls inside a region":   {"\x1b[1;1Htop\x1b[2;3r\x1b[2;1Ha\r\nb\r\nc", "top\nb\nc"},
		"wide characters":           {"\x1b[1;1H中文x\x1b[1;5Hy", "中文y\n\n"},
		"inserts and deletes":       {"\x1b[1;1Habcd\x1b[1;2H\x1b[2P\x1b[1;1H\x1b[1@z", "zad\n\n"},
		"lines go down and up":      {"\x1b[1;1Ha\r\nb\x1b[1;1H\x1b[1L\x1b[2M", "b\n\n"},
	} {
		if got := WaitScreen(tc[0], 8, 3); got != tc[1] {
			t.Errorf("%s: %q, want %q", name, got, tc[1])
		}
	}
	if got := WaitScreen(full, 0, 0); got != full {
		t.Error("an unknown size must leave the tail as it is")
	}
}
