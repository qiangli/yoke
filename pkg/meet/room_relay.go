package meet

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// RoomRelaySource names the trusted entry point that accepted the message.
type RoomRelaySource string

const (
	RoomRelayBell   RoomRelaySource = "bell"
	RoomRelayWeb    RoomRelaySource = "web"
	RoomRelayVendor RoomRelaySource = "vendor"
	RoomRelayKlatch RoomRelaySource = "klatch"
)

type RoomRelayOrigin struct {
	Source    RoomRelaySource `json:"source"`
	RequestID string          `json:"request_id,omitempty"`
}

var errRoomRelayConflict = errors.New("meet: relay request ID already used for a different message")

// PostRoomRelay accepts a room-wide message from an authenticated human.
// Callers must determine member and source from their own trusted context.
// Only new web and vendor posts start turns. Replayed receipts never do.
// Supply the same request ID when retrying an operation after losing a receipt.
func PostRoomRelay(ref, member, text string, origin RoomRelayOrigin) (Event, error) {
	return postRoomRelay(ref, member, text, origin, nil)
}

func roomRelayMember(ref, member string) (*State, string, error) {
	if ref == "" || member == "" {
		return nil, "", errGatewayRoom
	}
	st, err := roomOf(ref)
	if err != nil || st.ID != ref || st.Status != "open" || st.DMRole != "" {
		return nil, "", errGatewayRoom
	}
	seat := roomHumanMember(st, member)
	if seat == "" {
		return nil, "", errGatewayRoom
	}
	return st, seat, nil
}

func postRoomRelay(ref, member, text string, origin RoomRelayOrigin, client *RoomOAuthClient) (Event, error) {
	return postRoomRelayFor(ref, member, text, origin, client, false)
}

func postRoomRelayFor(ref, member, text string, origin RoomRelayOrigin, client *RoomOAuthClient, allowLive bool) (Event, error) {
	member = strings.ToLower(strings.TrimSpace(member))
	switch origin.Source {
	case RoomRelayBell, RoomRelayWeb, RoomRelayVendor, RoomRelayKlatch:
	default:
		return Event{}, fmt.Errorf("meet: unknown room relay source")
	}
	if len(origin.RequestID) > 128 || strings.IndexFunc(origin.RequestID, func(r rune) bool {
		return r < '!' || r > '~'
	}) >= 0 {
		return Event{}, fmt.Errorf("meet: invalid room relay request ID")
	}
	text = strings.TrimSpace(text)
	if text == "" || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return Event{}, fmt.Errorf("meet: invalid room relay text")
	}
	st, _, err := roomRelayMember(ref, member)
	if err != nil {
		return Event{}, err
	}
	event := Event{
		Round: st.Round, Speaker: member, Role: string(RoleHuman), Kind: "human",
		Text: sanitizeTurn(text), TS: nowFn(), Relay: &origin, OAuthClient: client,
	}
	if client != nil && client.verifiedSeat != "" {
		event.Speaker = client.verifiedSeat
		event.Role = string(RoleParticipant)
		event.Kind = "message"
	}
	if st.chat() {
		if event.Kind == "human" {
			// A chat room's post carries its FIXED To line (A-236/A-237), so a
			// relayed page post is answered by the room's addressees exactly
			// like a direct one.
			event.To, event.AlsoTo = st.chatAddressLine()
		} else {
			if containsFold(st.ChatCc, event.Speaker) {
				return Event{}, chatCcRefusal(st, event.Speaker)
			}
			if !containsFold(st.ChatTo, event.Speaker) {
				return Event{}, fmt.Errorf("meet: %s is not an answering member of chat room %s", event.Speaker, st.roomRef())
			}
		}
	}
	accepted := func(err error) (Event, error) {
		if err == nil && st.chat() && event.Kind == "message" && !st.humanAttendee(event.Speaker) {
			markAnswered(st, event.Speaker)
		}
		if err == nil && (origin.Source == RoomRelayWeb || origin.Source == RoomRelayVendor) {
			answerPostFor(st, event, allowLive)
		}
		return event, err
	}
	if origin.RequestID == "" {
		return accepted(appendEvent(st.ID, event))
	}
	dir, err := storeDir(st.ID)
	if err != nil {
		return Event{}, err
	}
	release, err := lockAppend(dir)
	if err != nil {
		return Event{}, err
	}
	defer release()
	events, err := readRoomTranscript(st.ID)
	if err != nil {
		return Event{}, err
	}
	for _, previous := range events {
		if previous.Relay == nil || *previous.Relay != origin || previous.Speaker != member {
			continue
		}
		if previous.Text != event.Text {
			return Event{}, errRoomRelayConflict
		}
		return previous, nil
	}
	return accepted(writeEventLocked(dir, event))
}
