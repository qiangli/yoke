package meet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social"
)

// RoomOAuthClient describes the OAuth registration used to carry a room post.
type RoomOAuthClient struct {
	verifiedSeat string
	ID           string `json:"id"`
	Name         string `json:"name"`
}

var errGatewayRoom = errors.New("meet room unavailable to this member")

// GatewayRoom serves the typed operations after the host has checked its Meet
// app audience. Room visibility is limited to existing human attendees. A
// gateway client never creates a seat or supplies its own acting identity.
func GatewayRoom(member, clientName, clientID, verb, ref, text string, after int, verifiedSeat ...string) ([]byte, error) {
	if member == "" || clientID == "" || after < 0 {
		return nil, errGatewayRoom
	}
	author := member
	var account string
	if len(verifiedSeat) > 1 {
		return nil, fmt.Errorf("%w: multiple gateway seats; reconnect the client and call hosts()", errGatewayRoom)
	}
	if len(verifiedSeat) == 1 && verifiedSeat[0] != "" {
		var ok bool
		_, account, ok = bus.SplitSeatAddress(verifiedSeat[0])
		if !ok {
			return nil, fmt.Errorf("%w: invalid gateway seat; reconnect the client and call hosts()", errGatewayRoom)
		}
		author = verifiedSeat[0]
	}
	// The caller can identify its verified seat even when the display card is unavailable.
	profileForView := func() (social.Profile, error) {
		profile, err := bus.PairedSeatProfile(context.Background())
		if account != "" && (err != nil || profile.ID == "") {
			return social.Profile{ID: account}, nil
		}
		return profile, err
	}
	if verb == "room_list" {
		profile, err := profileForView()
		if err != nil {
			return nil, err
		}
		rooms, err := Rooms()
		if err != nil {
			return nil, errGatewayRoom
		}
		visible := make([]RoomSummary, 0)
		for _, room := range rooms {
			st, err := loadState(room.ID)
			if err == nil && st.Status == "open" && st.DMRole == "" && roomHumanMember(st, member) != "" {
				for i, seat := range room.Members {
					room.Members[i] = bus.DisplayAccountSeat(seat, profile)
				}
				if isOutpostChat(st) {
					names := sharedRoster(st, storageHost())
					for i, seat := range names {
						names[i] = bus.DisplayAccountSeat(seat, profile)
					}
					room.Topic = "Chat: " + strings.Join(names, ", ")
				}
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
	if err != nil || st.ID != ref || st.Status != "open" || st.DMRole != "" {
		return nil, errGatewayRoom
	}
	memberSeat := roomHumanMember(st, member)
	if memberSeat == "" {
		return nil, errGatewayRoom
	}
	// OAuth attribution observed here is what later offers this client to
	// its own person in the Shape button's picker.
	shapeSeen(ShapeParty{Member: memberSeat, Client: clientName, ClientID: clientID})
	if verb == "room_brief" {
		return gatewayRoomBrief(st, member, clientName, clientID)
	}
	profile, err := profileForView()
	if err != nil {
		return nil, err
	}
	switch verb {
	case "room_read":
		return gatewayRoomPage(st.ID, member, memberSeat, author, after, profile)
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
		if author != member {
			client.verifiedSeat = author
		}
		var ev Event
		if to == "" {
			ev, err = postRoomRelay(st.ID, member, text, RoomRelayOrigin{Source: RoomRelayVendor}, client)
		} else {
			ev, err = postAs(st, author, to, text, client)
		}
		if err != nil {
			return nil, err
		}
		return json.Marshal(displayRoomEvent(ev, profile))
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

func displayRoomEvent(ev Event, profile social.Profile) Event {
	ev.Speaker = bus.DisplayAccountSeat(ev.Speaker, profile)
	ev.To = bus.DisplayAccountSeat(ev.To, profile)
	ev.FromSeat = bus.DisplayAccountSeat(ev.FromSeat, profile)
	for i, seat := range ev.AlsoTo {
		ev.AlsoTo[i] = bus.DisplayAccountSeat(seat, profile)
	}
	return ev
}

func gatewayRoomPage(id, member, seat, author string, after int, profile social.Profile) ([]byte, error) {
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
		if addressedEvent(event) && !authoredBy(event, author) && !directedEvent(event, author) && !authoredBy(event, member) && !directedEvent(event, member) && !directedEvent(event, seat) {
			page.Next++
			continue
		}
		if len(page.Events) == 20 {
			page.More = true
			break
		}
		page.Next++
		page.Events = append(page.Events, UnreadRecord{Seq: int64(page.Next), Event: displayRoomEvent(event, profile)})
	}
	return json.Marshal(page)
}

// gatewayRoomBrief is the pull answer to "what needs me here": the shape
// requests addressed to this member's client, the member's own requests and
// their states, and who the member may ask. An always-on assistant polls it
// on a schedule; each poll renews the claims that client holds.
func gatewayRoomBrief(st *State, member, clientName, clientID string) ([]byte, error) {
	brief, err := ShapeRequestsFor(st.ID, ShapeParty{Member: member, Client: clientName, ClientID: clientID})
	if err != nil {
		return nil, err
	}
	choices, err := shapeChoices(st, member)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Room string `json:"room"`
		ShapeBrief
		Choices []ShapeChoice `json:"choices"`
	}{st.ID, brief, choices})
}

// ShapeHandoff is the input of the typed shape_handoff operation.
type ShapeHandoff struct {
	// Action is request, claim, candidate, approve, deny or show.
	Action string `json:"action"`
	// ID names the request for every action but request.
	ID string `json:"id,omitempty"`
	// To is a choice id or @address from room_brief, for request.
	To    string `json:"to,omitempty"`
	URL   string `json:"url,omitempty"`
	Title string `json:"title,omitempty"`
	Note  string `json:"note,omitempty"`
	// Candidate is a reference to the shaped result, for candidate.
	Candidate string `json:"candidate,omitempty"`
	Summary   string `json:"summary,omitempty"`
}

// GatewayShape serves shape_handoff for a member's client, after the host
// has checked its Meet app audience. The acting identity is the member on
// the OAuth token and the client the gateway attributed; neither comes from
// the arguments.
func GatewayShape(member, clientName, clientID, ref string, in ShapeHandoff) ([]byte, error) {
	if member == "" || clientID == "" || ref == "" {
		return nil, errGatewayRoom
	}
	who := ShapeParty{Member: member, Client: clientName, ClientID: clientID}
	var (
		r   *ShapeRequest
		err error
	)
	switch in.Action {
	case "request":
		r, err = ShapeRequestCreate(ref, member, in.To, in.URL, in.Title, in.Note)
	case "claim":
		r, err = ShapeRequestClaim(ref, in.ID, who)
	case "candidate":
		r, err = ShapeRequestCandidate(ref, in.ID, who, in.Candidate, in.Summary)
	case "approve", "deny":
		r, err = ShapeRequestDecide(ref, in.ID, member, in.Action == "approve")
	case "show":
		r, err = ShapeRequestGet(ref, in.ID, who)
	default:
		return nil, shapeRefusal("unknown action %q", in.Action)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(r)
}
