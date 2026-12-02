package browsercmd

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/browser/live"
	"github.com/qiangli/yoke/pkg/meet"
)

// handoffWorld runs the hand-off against the real meet store and claim
// ledger, isolated, with the operator "tester" and one connected assistant.
func handoffWorld(t *testing.T) (*shapeWorld, string) {
	t.Helper()
	w := newShapeWorld(t)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_COORD_DIR", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// The popup polls the picker; that alone opens no room.
	if out, err := shapeHandoff(context.Background(), "agents", ""); err != nil || out["room"] != nil || shapeRoomSeen("tester") != "" {
		t.Fatalf("reading the picker opened a room: %v, %v", out, err)
	}
	room, err := shapeRoomOf("tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := meet.GatewayRoom("tester", "dots", "client-1", "room_brief", room, "", 0); err != nil {
		t.Fatal(err)
	}
	return w, room
}

// A picked assistant is not steered or mailed: the press becomes a shape
// request it claims. The picker then shows the request's state, and the
// operator approves the candidate from the popup.
func TestShapePickedAssistantGetsARequestItClaims(t *testing.T) {
	w, room := handoffWorld(t)
	w.members = append(w.members, w.session("codex"))

	out, err := shapeHandoff(context.Background(), "agents", "")
	if err != nil {
		t.Fatal(err)
	}
	choices := out["choices"].([]meet.ShapeChoice)
	var id string
	for _, c := range choices {
		if c.Group == meet.ShapeGroupAssistant && c.Label == "dots" {
			id = c.ID
		}
	}
	if id == "" {
		t.Fatalf("the connected assistant is not in the picker: %+v", choices)
	}

	rec, err := deliverShape(context.Background(), live.ShapeMessage{
		Browser: "chrome", Port: live.BrowserPort("chrome"), TabID: 7, URL: "https://example.com/a", Title: "A",
		Note: "make the header sticky", Who: id, At: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Via != "request" || rec.To != "@tester.dots" || !strings.Contains(rec.Status, "handed to @tester.dots as shape request ") || !strings.Contains(rec.Status, "expires at ") {
		t.Fatalf("receipt: %+v", rec)
	}
	if len(w.steers)+len(w.dms)+len(w.pubs) != 0 {
		t.Fatalf("an assistant cannot be steered or mailed; it pulls: %+v %+v %+v", w.steers, w.dms, w.pubs)
	}

	dots := meet.ShapeParty{Member: "tester", Client: "dots", ClientID: "client-1"}
	brief, err := meet.ShapeRequestsFor(room, dots)
	if err != nil || len(brief.ForYou) != 1 {
		t.Fatalf("the assistant's pull: %+v, %v", brief, err)
	}
	req := brief.ForYou[0]
	if req.URL != "https://example.com/a" || !strings.Contains(req.Note, "make the header sticky") || !strings.Contains(req.Note, "--id 7 text") {
		t.Fatalf("request: %+v", req)
	}
	// While it waits, the popup's row carries the way into the assistant's
	// own UI; the message names the room and the request.
	meet.SetShapeLaunchers(func() []meet.ShapeLauncher {
		return []meet.ShapeLauncher{{Clients: []string{"dots"}, URL: "https://assistant.example.test/new", Prefill: "q"}}
	})
	t.Cleanup(func() { meet.SetShapeLaunchers(nil) })
	out, err = shapeHandoff(context.Background(), "agents", "")
	if err != nil {
		t.Fatal(err)
	}
	if rows := out["requests"].([]*meet.ShapeRequestView); len(rows) != 1 || rows[0].Launch == nil || !rows[0].Launch.Prefilled ||
		!strings.HasPrefix(rows[0].Launch.URL, "https://assistant.example.test/new?q=") ||
		!strings.Contains(rows[0].Launch.Text, room) || !strings.Contains(rows[0].Launch.Text, req.ID) {
		t.Fatalf("the waiting row's launch: %+v", rows)
	}
	if _, err := shapeHandoff(context.Background(), "approve", req.ID); err == nil {
		t.Fatal("approved before there was a candidate")
	}
	if _, err := meet.ShapeRequestClaim(room, req.ID, dots); err != nil {
		t.Fatal(err)
	}
	if _, err := meet.ShapeRequestCandidate(room, req.ID, dots, "c1", "header is sticky"); err != nil {
		t.Fatal(err)
	}
	out, err = shapeHandoff(context.Background(), "agents", "")
	if err != nil {
		t.Fatal(err)
	}
	if mine := out["requests"].([]*meet.ShapeRequestView); len(mine) != 1 || mine[0].State != meet.ShapeCandidate || mine[0].Candidate != "c1" {
		t.Fatalf("the popup's rows: %+v", mine)
	}
	out, err = shapeHandoff(context.Background(), "approve", req.ID)
	if err != nil || out["request"].(*meet.ShapeRequestView).State != meet.ShapeApproved {
		t.Fatalf("approve: %v, %v", out, err)
	}
}

// An agent that is not on the operator's list is refused, and nothing is
// sent anywhere else instead.
func TestShapePickedAgentMustBeOnTheList(t *testing.T) {
	w, _ := handoffWorld(t)
	_, err := deliverShape(context.Background(), live.ShapeMessage{TabID: 7, Who: "assistant:nobody", At: time.Now()})
	if err == nil || !strings.Contains(err.Error(), "not one of your agents") {
		t.Fatalf("err = %v", err)
	}
	if len(w.steers)+len(w.dms)+len(w.pubs) != 0 {
		t.Fatalf("a refused pick was delivered some other way")
	}
}
