package meet

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pairAccountSeat(t *testing.T) {
	t.Helper()
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/profile" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"id":"p-owner","cards":{"public":{"display_name":"Room Owner"}}}`)
	}))
	t.Cleanup(hub.Close)
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	dir := filepath.Join(config, "outpost")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(fmt.Sprintf(`{"cloudbox":{"host":"primary","portal_url":%q,"token":"fixture"}}`, hub.URL)), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestAccountSeatOwnerAdmission(t *testing.T) {
	roster := []string{"reader@p-owner", "writer@p-owner"}
	ev := SharedEvent{From: roster[0], Roster: roster, RoomID: outpostChatID(roster), storage: "fixture", ownsStorage: true, ownerProfileID: "p-owner"}
	if err := admitOwnedStoreSender(ev, "primary"); err != nil {
		t.Error(err)
	}
	if err := validateOutpostChatRoster(ev, "primary"); err != nil {
		t.Error(err)
	}
	ev.ownsStorage = false
	if err := admitOwnedStoreSender(ev, "primary"); err == nil {
		t.Fatal("account seat admitted to member store")
	}
}

func TestGatewayVerifiedAccountSeat(t *testing.T) {
	pairAccountSeat(t)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	const member = "member@example.invalid"
	st, err := Create(CreateOptions{Board: true, Human: member, Topic: "Fixture"})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"first", "@" + member + " second"} {
		raw, err := GatewayRoom(member, "writer", "fixture", "room_post", st.ID, text, 0, "writer@p-owner")
		if err != nil || strings.Contains(string(raw), "p-owner") || !strings.Contains(string(raw), "Room Owner") {
			t.Fatalf("post = %s, %v", raw, err)
		}
	}
	events, err := readRoomTranscript(st.ID)
	if err != nil || len(events) != 2 || events[0].Speaker != "writer@p-owner" || events[1].Speaker != events[0].Speaker {
		t.Fatalf("stored events = %+v, %v", events, err)
	}
	raw, err := GatewayRoom(member, "writer", "fixture", "room_read", st.ID, "", 0, "writer@p-owner")
	if err != nil || strings.Contains(string(raw), "p-owner") || !strings.Contains(string(raw), "Room Owner") {
		t.Fatalf("read = %s, %v", raw, err)
	}
}
