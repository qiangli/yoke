package meet

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestGatewayRoomKeepsMemberIdentity(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	const memberA = "member-a@example.test"
	const memberB = "member-b@example.test"
	const outsider = "outsider@example.test"
	st, err := Create(CreateOptions{Topic: "Circle room", Board: true, Human: memberA})
	if err != nil {
		t.Fatal(err)
	}
	st.Observers = []string{memberB}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	private, err := Create(CreateOptions{Topic: "Separate room", Board: true, Human: outsider})
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{memberA, memberB} {
		raw, err := GatewayRoom(member, "client", "id", "room_list", "", "", 0)
		if err != nil || !strings.Contains(string(raw), st.ID) || strings.Contains(string(raw), private.ID) {
			t.Fatalf("%s list: %s, %v", member, raw, err)
		}
	}
	for _, verb := range []string{"room_read", "room_post"} {
		if _, err := GatewayRoom(outsider, "client", "id", verb, st.ID, "refused", 0); !errors.Is(err, errGatewayRoom) {
			t.Fatalf("outsider %s: %v", verb, err)
		}
	}
	if _, err := GatewayRoom(memberB, "muse", "id-b", "room_read", strconv.Itoa(st.Room), "", 0); !errors.Is(err, errGatewayRoom) {
		t.Fatalf("reusable door: %v", err)
	}

	raw, err := GatewayRoom(memberA, "dots", "id-a", "room_post", st.ID, "@"+memberB+" first message", 0)
	if err != nil {
		t.Fatal(err)
	}
	var event Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	if event.Speaker != memberA || event.To != memberB || event.Text != "first message" ||
		event.OAuthClient == nil || *event.OAuthClient != (RoomOAuthClient{Name: "dots", ID: "id-a"}) {
		t.Fatalf("bad receipt: %+v (%s)", event, raw)
	}
	if _, err := GatewayRoom(memberB, "muse", "id-b", "room_post", st.ID, "second message", 0); err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{memberA, memberB} {
		raw, err = GatewayRoom(member, "client", "id", "room_read", st.ID, "", 0)
		if err != nil || !strings.Contains(string(raw), "first message") || !strings.Contains(string(raw), "second message") {
			t.Fatalf("%s read: %s, %v", member, raw, err)
		}
	}
	saved, err := loadState(st.ID)
	if err != nil || len(saved.Participants) != 0 || len(saved.Observers) != 1 {
		t.Fatalf("posting changed room seats: %+v, %v", saved, err)
	}
}
