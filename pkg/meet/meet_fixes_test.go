package meet

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A meet turn is the room's record: a reply larger than the reader budget
// must land in the transcript and the per-turn file in full, not as an
// elision marker pointing at a spill nobody can recover.
func TestRunTurnRecordsFullReplyBeyondReaderBudget(t *testing.T) {
	st := newTestSession(t)
	reply := strings.Repeat("the seat's full argument, kept whole. ", 2999) + "the seat's full argument, kept whole."
	if len(reply) <= 40960 {
		t.Fatalf("test reply must exceed the default reader budget, got %d bytes", len(reply))
	}
	ev, err := runTurn(context.Background(), st, "codex", "verb set", fakeRunner{reply: reply})
	if err != nil {
		t.Fatalf("runTurn: %v", err)
	}
	want := reply + " [codex]"
	if ev.Text != want {
		t.Fatalf("turn text = %d bytes %q..., want the full %d-byte reply", len(ev.Text), ev.Text[:min(len(ev.Text), 120)], len(want))
	}
	if strings.Contains(ev.Text, "elided") {
		t.Fatalf("turn text holds an elision marker instead of the reply: %q", ev.Text[:120])
	}
	events, err := readTranscript(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Text != want {
		t.Fatalf("transcript must hold the full reply, got %+v", events)
	}
	if ev.File == "" {
		t.Fatal("turn must carry its per-turn file")
	}
	body, err := os.ReadFile(ev.File)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != want {
		t.Fatalf("turn file = %d bytes, want the full %d-byte reply", len(body), len(want))
	}
}

// A room already stored with a relative --context path (opened before the
// open-time resolution) must still read its files on a turn run from another
// directory: turns resolve them against the room's cwd.
func TestRunTurnResolvesLegacyRelativeContextAgainstRoomCwd(t *testing.T) {
	st := newTestSession(t)
	if err := os.WriteFile(filepath.Join(st.Cwd, "brief.md"), []byte("the brief"), 0o644); err != nil {
		t.Fatal(err)
	}
	st.Context = []string{"brief.md"}
	t.Chdir(t.TempDir())
	ev, err := runTurn(context.Background(), st, "codex", "verb set", fakeRunner{reply: "read it"})
	if err != nil {
		t.Fatalf("runTurn from another directory: %v — fix: bashy meet open --context %s", err, filepath.Join(st.Cwd, "brief.md"))
	}
	if !strings.Contains(ev.Text, "read it") {
		t.Fatalf("turn = %q, want the seat's reply", ev.Text)
	}
}

// `meet open --context ../brief.md` must store an absolute path: a dispatch
// run from another directory resolves the room's files, not the caller's cwd.
func TestOpenResolvesRelativeContextToAbsolute(t *testing.T) {
	dir := t.TempDir()
	room := filepath.Join(dir, "room")
	if err := os.Mkdir(room, 0o755); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(dir, "brief.md")
	if err := os.WriteFile(brief, []byte("the brief"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(room)
	sf := sessionFlags{topic: "t", secretary: "claude", participants: []string{"codex"}, context: []string{"../brief.md"}}
	st, err := sf.newState()
	if err != nil {
		t.Fatalf("newState: %v", err)
	}
	if len(st.Context) != 1 {
		t.Fatalf("Context = %v, want one file", st.Context)
	}
	if !filepath.IsAbs(st.Context[0]) {
		t.Fatalf("Context[0] = %q, want an absolute path stored at open", st.Context[0])
	}
	if st.Context[0] != brief {
		t.Fatalf("Context[0] = %q, want %q", st.Context[0], brief)
	}
	// From any other working directory the stored path still reads.
	t.Chdir(t.TempDir())
	if _, err := os.ReadFile(st.Context[0]); err != nil {
		t.Fatalf("stored context must read from another directory (fix: bashy meet open --context %s): %v", brief, err)
	}
}
