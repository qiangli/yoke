package meet

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/lens/stream"
	"github.com/qiangli/yoke/pkg/room"
)

func TestPresentInRoomJoinsRosterWithLiveMembers(t *testing.T) {
	st := &State{ID: "r1", Topic: "t", Status: "open", Participants: []string{"alice", "Bob Smith", "carol"}, Human: "human"}
	members := []room.Card{
		{ID: room.AgentClaimID("alice"), Nick: "alice"},
		{ID: "someone-else", Nick: "Bob Smith"},
	}
	got := presentInRoom(st, members)
	if len(got) != 2 || got[0] != "alice" || got[1] != "Bob Smith" {
		t.Fatalf("present = %v, want [alice Bob Smith]", got)
	}
	empty := presentInRoom(st, nil)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("present for empty room = %v, want empty non-nil list", empty)
	}
	if b, _ := json.Marshal(map[string]any{"present": empty}); string(b) != `{"present":[]}` {
		t.Fatalf("empty present marshals as %s, want [] never null", b)
	}
}

func TestMeetListGraphCarriesPresent(t *testing.T) {
	rooms := []*State{{ID: "a-room", Room: 1, Topic: "First", Status: "open", Participants: []string{"steward", "ghost"}}}
	var out bytes.Buffer
	if err := writeMeetListGraphPresent(&out, rooms, "", []room.Card{{ID: "steward", Nick: "steward"}}); err != nil {
		t.Fatal(err)
	}
	g, err := stream.Decode(strings.NewReader(out.String()), stream.DecodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var attrs map[string]any
	for _, n := range g.Nodes {
		if n.Type == "meet/room" {
			attrs = n.Attrs
		}
	}
	present, _ := attrs["present"].([]any)
	if len(present) != 1 || present[0] != "steward" {
		t.Fatalf("present attr = %v, want [steward]", attrs["present"])
	}
}

func TestMeetShowJSONCarriesPresent(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	st := saveMeeting(t, "show-present-room", 1, "open")
	prev := meetLiveMembers
	meetLiveMembers = func() ([]room.Card, error) { return []room.Card{{ID: "human", Nick: "human"}}, nil }
	defer func() { meetLiveMembers = prev }()
	_ = time.Now
	cmd := newShowCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{st.ID, "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Present []string `json:"present"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Present == nil {
		t.Fatalf("present missing or null in show json:\n%s", out.String())
	}
}

// A listing must stay cheap on a host with hundreds of saved rooms: a room
// that is over has nobody present, whoever is live on the host, and no name
// is resolved for it (resolving once listed the whole instance store per
// roster name and made `meet list --json` run for minutes).
func TestPresentInRoomSkipsRoomsThatAreOver(t *testing.T) {
	members := []room.Card{{ID: room.AgentClaimID("alice"), Nick: "alice"}}
	for _, status := range []string{"closed", "abandoned"} {
		st := &State{ID: "r", Topic: "t", Status: status, Participants: []string{"alice"}}
		if got := presentInRoom(st, members); got == nil || len(got) != 0 {
			t.Fatalf("present in a %s room = %v, want empty non-nil list", status, got)
		}
	}
}

func TestPresentInRoomScalesWithManyRooms(t *testing.T) {
	members := []room.Card{{ID: room.AgentClaimID("alice"), Nick: "alice"}}
	start := time.Now()
	for i := 0; i < 2000; i++ {
		st := &State{ID: "r", Topic: "t", Status: "open", Participants: []string{"alice", "bob", "carol", "dave"}}
		if got := presentInRoom(st, members); len(got) != 1 {
			t.Fatalf("present = %v, want [alice]", got)
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("2000 rooms took %s; presence must not load a catalog per name", d)
	}
}
