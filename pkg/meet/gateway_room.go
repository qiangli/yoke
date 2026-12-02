package meet

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
)

// RoomOAuthClient describes the OAuth registration used to carry a room post.
type RoomOAuthClient struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

var errGatewayRoom = errors.New("meet room unavailable to this member")

// GatewayRoom serves the typed operations after the host has checked its Meet
// app audience. Room visibility is limited to existing human attendees. A
// gateway client never creates a seat or supplies its own acting identity.
func GatewayRoom(member, clientName, clientID, verb, ref, text string, after int) ([]byte, error) {
	if member == "" || clientID == "" || after < 0 {
		return nil, errGatewayRoom
	}
	if verb == "room_list" {
		rooms, err := Rooms()
		if err != nil {
			return nil, errGatewayRoom
		}
		visible := make([]RoomSummary, 0)
		for _, room := range rooms {
			st, err := loadState(room.ID)
			if err == nil && st.Status == "open" && roomHumanMember(st, member) != "" {
				visible = append(visible, room)
			}
		}
		return json.Marshal(visible)
	}

	// The gateway names durable room IDs. A reused short door number must
	// never point an old vendor request at a different room.
	if ref == "" {
		return nil, errGatewayRoom
	}
	st, err := roomOf(ref)
	if err != nil || st.ID != ref || st.Status != "open" {
		return nil, errGatewayRoom
	}
	memberSeat := roomHumanMember(st, member)
	if memberSeat == "" {
		return nil, errGatewayRoom
	}
	switch verb {
	case "room_read":
		return gatewayRoomPage(st.ID, member, memberSeat, after)
	case "room_post":
		if err := bus.ValidateCoordinationBody(text); err != nil {
			return nil, err
		}
		// Match the existing Meet composer syntax. The same PostAs resolver
		// handles the resulting explicit addressee.
		var to string
		if fields := strings.Fields(text); len(fields) > 1 && strings.HasPrefix(fields[0], "@") {
			to = fields[0]
			text = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), to))
		}
		client := &RoomOAuthClient{ID: clientID, Name: clientName}
		var ev Event
		if to == "" {
			ev, err = postRoomRelay(st.ID, member, text, RoomRelayOrigin{Source: RoomRelayVendor}, client)
		} else {
			ev, err = postAs(st, member, to, text, client)
		}
		if err != nil {
			return nil, err
		}
		return json.Marshal(ev)
	default:
		return nil, errGatewayRoom
	}
}

// Match the established human seat against the exact account on the OAuth
// token. A host's unpaired handle alone cannot name an OAuth principal.
func roomHumanMember(st *State, member string) string {
	if st.humanAttendee(member) {
		return member
	}
	catalog := fleet.New()
	for _, seat := range append([]string{st.Human}, st.Observers...) {
		if person, ok := catalog.Person(seat); ok && strings.EqualFold(person.Email, member) {
			return seat
		}
	}
	return ""
}

func gatewayRoomPage(id, member, seat string, after int) ([]byte, error) {
	events, err := readRoomTranscript(id)
	if err != nil {
		return nil, errGatewayRoom
	}
	page := struct {
		Events []UnreadRecord `json:"events"`
		Next   int            `json:"next"`
		More   bool           `json:"more"`
	}{Events: make([]UnreadRecord, 0), Next: min(after, len(events))}
	for page.Next < len(events) {
		event := events[page.Next]
		if addressedEvent(event) && !authoredBy(event, member) && !directedEvent(event, member) && !directedEvent(event, seat) {
			page.Next++
			continue
		}
		if len(page.Events) == 20 {
			page.More = true
			break
		}
		page.Next++
		page.Events = append(page.Events, UnreadRecord{Seq: int64(page.Next), Event: event})
	}
	return json.Marshal(page)
}
