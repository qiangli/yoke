package meet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOwnedStoreSenderAdmission(t *testing.T) {
	st := newSharedBoard(t)
	st.Storage = "fixture-store"
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	dir := filepath.Join(config, "outpost")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(`{"cloudbox":{"host":"outpost-a"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ownedStore := func() bool { return true }
	for _, test := range []struct {
		name, sender, circle, room string
		ownsStorage                func() bool
		want                       bool
	}{
		{name: "owned", sender: "alice@outpost-a", ownsStorage: ownedStore, want: true},
		{name: "external", sender: "alice@outpost-external", ownsStorage: ownedStore},
		{name: "unqualified", sender: "alice", ownsStorage: ownedStore},
		{name: "member store", sender: "alice@outpost-a", ownsStorage: func() bool { return false }},
		{name: "contact envelope", sender: "alice@outpost-a", ownsStorage: ownedStore, circle: "team"},
		{name: "visitor envelope", sender: "alice@outpost-a", ownsStorage: ownedStore, room: visitorRoomPrefix + "fixture"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ev := SharedEvent{From: test.sender, storage: st.Storage, ownsStorage: test.ownsStorage,
				ChatCircle: test.circle, RoomID: test.room}
			err := admitOwnedStoreSender(ev)
			if (err == nil) != test.want || err != nil && !strings.Contains(err.Error(), "meet-storage-sender-not-seated") {
				t.Fatalf("admission = %v, wanted accept = %v", err, test.want)
			}
		})
	}
	ev := SharedEvent{ID: "first", RoomID: st.ID, From: "alice@outpost-a", Body: "plain text",
		storage: st.Storage, ownsStorage: ownedStore}
	if added, err := DeliverShared(ev, "outpost-a"); err != nil || !added {
		t.Fatalf("first delivery = %t, %v", added, err)
	}
	ev.From = "different@outpost-a"
	if added, err := DeliverShared(ev, "outpost-a"); err != nil || added {
		t.Fatalf("replay = %t, %v", added, err)
	}
	got, err := loadState(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.seated("alice") || got.seated("different") {
		t.Fatalf("replay changed the attendee list: %v", got.attendees())
	}

	// A first-time room cannot use its own roster to bypass ownership.
	ev.RoomID = "first-ordinary-room"
	ev.From = "other@outpost-external"
	ev.Roster = []string{ev.From}
	if added, err := DeliverShared(ev, "outpost-a"); err == nil || added {
		t.Fatalf("a self-listed foreign sender opened an owner meeting: %t, %v", added, err)
	}

	ev.Roster = []string{"alice@outpost-a", "other@outpost-external"}
	ev.RoomID = outpostChatID(ev.Roster)
	if added, err := DeliverShared(ev, "outpost-a"); err == nil || added {
		t.Fatalf("foreign sender opened an owner chat: %t, %v", added, err)
	}
	ev.From = ev.Roster[0]
	if added, err := DeliverShared(ev, "outpost-a"); err == nil || added {
		t.Fatalf("first post seated a foreign peer: %t, %v", added, err)
	}
}

func TestOldLocalRoomTranscriptStillReads(t *testing.T) {
	st := newSharedBoard(t)
	st.Shared, st.Session = false, ""
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	const speaker = "codex"
	if err := appendEvent(st.ID, Event{Speaker: speaker, Text: "before qualified wire seats", TS: fixedNow()}); err != nil {
		t.Fatal(err)
	}
	events, err := readRoomTranscript(st.ID)
	if err != nil || len(events) != 1 || events[0].Speaker != speaker {
		t.Fatalf("local room transcript = %+v, %v", events, err)
	}
}
