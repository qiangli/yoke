package meet

import (
	"bytes"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/lens/stream"
)

func TestMeetListGraphStream(t *testing.T) {
	rooms := []*State{
		{ID: "z-room", Room: 2, Topic: "Later", Status: "open", Participants: []string{"steward"}},
		{ID: "a-room", Room: 1, Topic: "First", Status: "open", Participants: []string{"human"}},
	}
	encode := func(ss []*State) string {
		t.Helper()
		var out bytes.Buffer
		if err := writeMeetListGraph(&out, ss, ""); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	first := encode(rooms)
	if got := encode([]*State{rooms[1], rooms[0]}); got != first {
		t.Fatalf("room enumeration changed stream bytes:\n%s\nversus\n%s", first, got)
	}
	g, err := stream.Decode(strings.NewReader(first), stream.DecodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Verify(); err != nil {
		t.Fatal(err)
	}
	if !g.Framed || g.Source != "meet:*" || len(g.Nodes) != 3 || len(g.Edges) != 2 {
		t.Fatalf("unexpected graph: %+v", g)
	}
	if g.Nodes[1].Ref != "meet:a-room" || g.Nodes[2].Ref != "meet:z-room" {
		t.Fatalf("room addresses are not stable: %+v", g.Nodes)
	}
	if g.Cursor == nil || g.Cursor.Binding.Provider != "meet" || g.Cursor.Binding.Revision != g.Rev {
		t.Fatalf("cursor is not bound to this snapshot: %+v", g.Cursor)
	}
}

func TestMeetListStatus(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	statuses := []string{"open", "closed", "abandoned"}
	for i, status := range statuses {
		saveMeeting(t, status+"-room", i+1, status)
	}
	run := func(args ...string) (string, error) {
		cmd := newListCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	out, err := run("--status", "open")
	if err != nil || !strings.Contains(out, "open-room") || strings.Contains(out, "closed-room") || strings.Contains(out, "abandoned-room") {
		t.Fatalf("filtered text = %q, err = %v", out, err)
	}
	out, err = run("--json", "--status", "closed, abandoned")
	if err != nil {
		t.Fatal(err)
	}
	g, err := stream.Decode(strings.NewReader(out), stream.DecodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Nodes) != 3 || g.Nodes[1].Ref != "meet:abandoned-room" || g.Nodes[2].Ref != "meet:closed-room" {
		t.Fatalf("filtered graph nodes = %+v", g.Nodes)
	}
	defaultOut, err := run("--json")
	if err != nil {
		t.Fatal(err)
	}
	if all, err := run("--json", "--status", "all"); err != nil || all != defaultOut {
		t.Fatalf("--status all differs from the default: %v", err)
	}
	if _, err := run("--status", "open,unknown"); err == nil || !strings.Contains(err.Error(), "unknown status") || !strings.Contains(err.Error(), "open, closed, abandoned, all") {
		t.Fatalf("unknown status error = %v", err)
	}
}
