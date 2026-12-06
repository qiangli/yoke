package meet

import (
	"context"
	"strings"
	"testing"
)

func TestTurnPromptPermitsRoomCommands(t *testing.T) {
	st := newTestSession(t)
	p := turnPrompt(st, "what next?")
	for _, want := range []string{
		"no file edits, no builds, no commits in a turn",
		`bashy meet tell ROOM --as SELF --to SEAT "..."`,
		"bashy approve request --kind decision --title",
		"bashy meet adopt ROOM",
		"Start work",
		"report",
		"bashy meet tell ROOM --as SELF",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("turn prompt missing %q:\n%s", want, p)
		}
	}
}

func directedTo(t *testing.T, st *State) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, reader := range []string{"codex", "opencode"} {
		directed, _, _, err := HistoryRecords(st.ID, reader, 0)
		if err != nil {
			t.Fatal(err)
		}
		out[reader] = len(directed)
	}
	return out
}

func transcriptTextCount(t *testing.T, st *State, substr string) int {
	t.Helper()
	events, err := readTranscript(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		n += strings.Count(e.Text, substr)
	}
	return n
}

func runFakeTurn(t *testing.T, st *State, speaker, reply string) {
	t.Helper()
	if _, err := runTurn(context.Background(), st, speaker, "question", fakeRunner{reply: reply}); err != nil {
		t.Fatalf("runTurn: %v", err)
	}
}

func TestTurnReplyAtSeatDeliversOnce(t *testing.T) {
	st := newTestSession(t) // participants codex, opencode
	runFakeTurn(t, st, "opencode", "@codex, please review")
	got := directedTo(t, st)
	if got["codex"] != 1 {
		t.Fatalf("directed = %v, want exactly one delivery to codex", got)
	}
	if got["opencode"] != 0 {
		t.Fatalf("directed = %v, want none to others", got)
	}
	if n := transcriptTextCount(t, st, "please review"); n != 1 {
		t.Fatalf("transcript holds reply text %d times, want exactly once (no copied delivery)", n)
	}
}

func TestTurnReplyUnknownSeatNotDeliveredAndNoted(t *testing.T) {
	st := newTestSession(t)
	runFakeTurn(t, st, "opencode", "@unknown, please review")
	if got := directedTo(t, st); got["codex"] != 0 || got["opencode"] != 0 {
		t.Fatalf("directed = %v, want no delivery for @unknown", got)
	}
	events, err := readTranscript(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	var noted bool
	for _, e := range events {
		if e.Kind == "note" && strings.Contains(e.Text, "@unknown") &&
			strings.Contains(e.Text, "not a seat") && strings.Contains(e.Text, "codex") &&
			strings.Contains(e.Text, "opencode") && strings.Contains(e.Text, "bashy meet tell") {
			noted = true
		}
	}
	if !noted {
		t.Fatalf("no transcript note for @unknown with cause, roster and fix: %+v", events)
	}
}

func TestTurnReplyAtSeatInCodeSpanNotDelivered(t *testing.T) {
	st := newTestSession(t)
	runFakeTurn(t, st, "opencode", "Run `@codex, please review` literally")
	if got := directedTo(t, st); got["codex"] != 0 || got["opencode"] != 0 {
		t.Fatalf("directed = %v, want no delivery for @Name inside a code span", got)
	}
}

func TestTurnReplyAtSeatOutpostDelivers(t *testing.T) {
	st := newTestSession(t)
	runFakeTurn(t, st, "opencode", "@codex@outpost-x, please review")
	if got := directedTo(t, st); got["codex"] != 1 || got["opencode"] != 0 {
		t.Fatalf("directed = %v, want exactly one delivery to codex for @codex@outpost-x", got)
	}
}

func TestTurnReplyTwoSeatsDeliversToBoth(t *testing.T) {
	st := newTestSession(t)
	runFakeTurn(t, st, "claude", "@codex, please review\n@opencode, please check")
	got := directedTo(t, st)
	if got["codex"] != 1 || got["opencode"] != 1 {
		t.Fatalf("directed = %v, want one delivery to each of codex and opencode", got)
	}
	if n := transcriptTextCount(t, st, "please review"); n != 1 {
		t.Fatalf("transcript holds reply text %d times, want exactly once", n)
	}
}

func TestTurnReplyEmailIsNotAMention(t *testing.T) {
	st := newTestSession(t)
	runFakeTurn(t, st, "opencode", "contact someone@example.com, or a.b@c, please")
	if got := directedTo(t, st); got["codex"] != 0 || got["opencode"] != 0 {
		t.Fatalf("directed = %v, want no delivery for an email address", got)
	}
	events, err := readTranscript(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Kind == "note" && strings.Contains(e.Text, "was not delivered") {
			t.Fatalf("email was noted as an undelivered mention: %+v", e)
		}
	}
}
