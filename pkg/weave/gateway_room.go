package weave

import (
	"github.com/google/uuid"
)

func gatewayRoomVerb(verb string) bool {
	switch verb {
	case "room_list", "room_read", "room_post":
		return true
	}
	return false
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
	id := uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:"+ev.Author+":"+d.IdempotencyKey))
	return ev.ID == id.String() && GatewayTaskMatchesMember(ev.Author, d.IdempotencyKey, d.TaskID)
}

// GatewayTaskMatchesMember verifies the gateway's caller-bound task ID.
func GatewayTaskMatchesMember(member, key, taskID string) bool {
	task := uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:task:"+member+":"+key))
	return member != "" && key != "" && taskID == task.String()
}
