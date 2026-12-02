package weave

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestGatewayRoomDirectiveRequiresGatewayEvent(t *testing.T) {
	const member = "member@example.test"
	var d gatewayDirective
	d.Verb, d.IdempotencyKey, d.Args.ClientID = "room_post", "post-key", "client-id"
	d.TaskID = uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:task:"+member+":"+d.IdempotencyKey)).String()
	ev := Event{Author: member, ID: uuid.NewString()}
	if authenticRoomDirective(ev, d) {
		t.Fatal("ordinary task event accepted as a room directive")
	}
	ev.ID = uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:"+member+":"+d.IdempotencyKey)).String()
	if !authenticRoomDirective(ev, d) {
		t.Fatal("gateway directive refused")
	}
	ev.Author = "other@example.test"
	if authenticRoomDirective(ev, d) {
		t.Fatal("different member accepted on the same event")
	}
}

// The Shape hand-off rides the room route on the pull side too: both tools
// are room verbs bound to the gateway's event, shape_handoff is a write, and
// its typed input arrives under args.shape.
func TestGatewayShapeHandoffDirectiveDecodesItsInput(t *testing.T) {
	for verb, writes := range map[string]bool{"room_brief": false, "shape_handoff": true, "room_post": true, "room_read": false} {
		if !gatewayRoomVerb(verb) || gatewayRoomWrites(verb) != writes {
			t.Fatalf("%s: room verb %v, writes %v, want writes %v", verb, gatewayRoomVerb(verb), gatewayRoomWrites(verb), writes)
		}
	}
	var d gatewayDirective
	raw := `{"verb":"shape_handoff","task_id":"t","idempotency_key":"k","host":"desk",
		"args":{"ref":"room-1","client":"dots","client_id":"c-1","shape":{"action":"candidate","id":"r1","candidate":"c9","summary":"done"}}}`
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	if d.Args.Ref != "room-1" || d.Args.ClientID != "c-1" || d.Args.Shape.Action != "candidate" ||
		d.Args.Shape.ID != "r1" || d.Args.Shape.Candidate != "c9" || d.Args.Shape.Summary != "done" {
		t.Fatalf("directive: %+v", d.Args)
	}
	effects, gated, err := gatewayRunEffects(d)
	if err != nil || len(gated) != 0 || len(effects) != 1 || effects[0] != "write" {
		t.Fatalf("effects = %v, gated = %v, %v", effects, gated, err)
	}
}
