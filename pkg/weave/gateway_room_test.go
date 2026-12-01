package weave

import (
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
