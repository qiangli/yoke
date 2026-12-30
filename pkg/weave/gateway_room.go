package weave

import (
	"encoding/json"
	"github.com/google/uuid"
)

func gatewayRoomVerb(verb string) bool {
	switch verb {
	case "room_list", "room_brief", "room_read", "room_post", "shape_handoff":
		return true
	}
	return false
}

// gatewayRoomWrites reports the room verbs that change the host's record.
func gatewayRoomWrites(verb string) bool {
	return verb == "room_post" || verb == "shape_handoff"
}

func authenticRoomDirective(ev Event, d gatewayDirective) bool {
	return d.Args.ClientID != "" && authenticGatewayDirective(ev, d)
}

func authenticGatewayDirective(ev Event, d gatewayDirective) bool {
	// Ordinary task-event writes have random IDs and cannot mint a gateway
	// directive. The gateway stamps both the author and this event ID.
	if ev.Author == "" || d.IdempotencyKey == "" {
		return false
	}
	return ev.ID == gatewayStampID(ev.Author, d.IdempotencyKey) && GatewayTaskMatchesMember(ev.Author, d.IdempotencyKey, d.TaskID)
}

func gatewayStampID(author, key string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:"+author+":"+key)).String()
}

// gatewayStamped reports whether the gateway itself wrote ev. A follow-up
// (approve, cancel, say) has its own key on another request's task, so only
// the event ID is compared here.
func gatewayStamped(ev Event) bool {
	var d struct {
		IdempotencyKey string `json:"idempotency_key"`
	}
	return json.Unmarshal(ev.Detail, &d) == nil && ev.Author != "" && d.IdempotencyKey != "" &&
		ev.ID == gatewayStampID(ev.Author, d.IdempotencyKey)
}

// GatewayTaskMatchesMember verifies the gateway's caller-bound task ID.
func GatewayTaskMatchesMember(member, key, taskID string) bool {
	task := uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:task:"+member+":"+key))
	return member != "" && key != "" && taskID == task.String()
}
