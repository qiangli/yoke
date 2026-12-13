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
