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

func TestGatewayRoomGrantUsesExistingAppAudience(t *testing.T) {
	var g gatewayRoomGrants
	if err := json.Unmarshal([]byte(`{
		"owner":"owner@example.test",
		"members":[{"email":"member@example.test","circle":"team"},{"email":"wrong@example.test","circle":"other"}],
		"groups":{"writers":["member@example.test","wrong@example.test"]},
		"apps":{"meet":[{"circles":["team"],"groups":["writers"]}],"bashy-mcp":[{}]}
	}`), &g); err != nil {
		t.Fatal(err)
	}
	for member, want := range map[string]bool{
		"owner@example.test": true, "member@example.test": true, "wrong@example.test": false, "stranger@example.test": false,
	} {
		if got := g.admits(member); got != want {
			t.Errorf("%s: admitted = %v, want %v", member, got, want)
		}
	}
}
