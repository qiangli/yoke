package meet

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/social"
)

// Shared rooms — one room on many hosts (Sprint 217, story 8).
//
// A shared board's transcript is the relay's: each post is appended locally
// (the durable copy on this host) and relayed to the repo session as a
// message carrying room:<id>; a host that drains the feed files it into a
// MIRROR of the room under the same id, seating whoever the post names. The
// same happens in the other direction, so people and agents on every host
// see one conversation. Dedupe is by the message's universal id, kept on the
// event as Origin{Source: "session:<uuid>"}. meet never imports the relay:
// RelayShared is the seam bashy wires to the session client; delivery calls
// DeliverShared directly (weave imports meet).

// RelayShared sends a shared room's post to the relay. Nil = no relay wired.
var RelayShared func(st *State, ev Event) error

// SharedSessionID answers "what session does this checkout belong to" for
// `meet open --shared`. Nil = no relay wired.
var SharedSessionID func() (string, error)

// sharedOriginPrefix marks an event copied from (or relayed to) the feed.
const sharedOriginPrefix = "session:"

// relayIfShared is called after a board post landed locally. A relay refusal
// is reported loudly: the post is on this host, and nowhere else.
func relayIfShared(st *State, ev Event) error {
	if !st.Shared {
		return nil
	}
	if st.Storage != "" {
		return relaySharedStorage(context.Background(), st, ev)
	}
	if RelayShared == nil {
		return nil
	}
	if err := RelayShared(st, ev); err != nil {
		return fmt.Errorf("meet: posted to %s on this host, but the relay refused it — colleagues on other hosts will not see it: %w", st.ID, err)
	}
	return nil
}

// SharedEvent is one room post as it arrives from the feed.
type SharedEvent struct {
	ID         string    `json:"id"` // the message's universal id
	RoomID     string    `json:"room_id"`
	Topic      string    `json:"topic"`
	Session    string    `json:"session,omitempty"`
	ChatCircle string    `json:"chat_circle,omitempty"`
	Circle     string    `json:"circle,omitempty"`    // circle name for the hub delivery buffer
	FromSeat   string    `json:"from_seat,omitempty"` // originating seat for profile-addressed chat
	VisitorApp string    `json:"visitor_app,omitempty"`
	Roster     []string  `json:"roster"`           // seats as the sender's host knows them (<name>@<host>, persons)
	From       string    `json:"from"`             // <name>@<host>
	To         string    `json:"to"`               // "" (the room) or a seat
	ToAll      bool      `json:"to_all,omitempty"` // said by the sender: to the whole room
	Kind       string    `json:"kind"`             // "message" | "invite" | "kick" — defaults to message
	Body       string    `json:"body"`
	At         time.Time `json:"at"`

	Organizer string `json:"organizer,omitempty"`
	Account   string `json:"account,omitempty"` // posting profile for circle admission
	OpenGroup string `json:"open_group,omitempty"`
	Seat      string `json:"seat,omitempty"` // admitted seat, announced by the organizer

	FromParty *bus.Party `json:"from_party,omitempty"` // instance identity for an owned-outpost chat seat

	storage          string                  // source store supplied by the delivery pass, outside the envelope
	contactSpeaker   string                  // display attribution for an incoming contact chat
	contactNote      string                  // reason for dropping an incoming contact seat claim
	contact          *contactChat            // local metadata from the circle membership check
	ownerProfileID   string                  // from the local owner-store lookup, never the envelope
	ownsStorage      bool                    // source matches the paired account's dedicated store
	circleProfile    *social.Profile         // paired account, read by store intake
	publishAdmission func(SharedEvent) error // publisher supplied by store intake
	buffered         bool                    // delivered through the hub buffer, not read from a store file
}

// DeliverShared files one feed post into the local mirror of its room,
// creating the mirror on first sight. Returns false when the event was
// already filed (the uuid is on the transcript) or is this host's own post.
func DeliverShared(ev SharedEvent, myHost string) (bool, error) {
	return deliverShared(ev, myHost, false)
}

func deliverShared(ev SharedEvent, myHost string, localSend bool) (bool, error) {
	if ev.RoomID == "" || ev.ID == "" {
		return false, fmt.Errorf("meet: shared event needs a room id and a message id")
	}
	if strings.HasPrefix(ev.RoomID, contactChatPrefix) && ev.contact == nil {
		return false, fmt.Errorf("meet: [contact-chat-envelope-required] room %s requires circle storage; inspect it with bashy chat list", ev.RoomID)
	}
	visitorRoom := strings.HasPrefix(ev.RoomID, visitorRoomPrefix)
	outpostChat := strings.HasPrefix(ev.RoomID, outpostChatPrefix)
	if visitorRoom && !validVisitorRoomEvent(ev) {
		return false, storeSenderUnseated(ev)
	}
	// Hold the append lock across mirror creation, admission and dedupe so
	// overlapping passes cannot file the same id or choose different rosters.
	dir, err := storeDir(ev.RoomID)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	release, err := lockAppend(dir)
	if err != nil {
		return false, err
	}
	defer release()

	if _, fromHost, qualified := bus.SplitSeatAddress(ev.From); !localSend && qualified && strings.EqualFold(fromHost, myHost) {
		events, err := readTranscript(ev.RoomID)
		if err != nil && !os.IsNotExist(err) {
			return false, err
		}
		if hasSharedMessage(events, ev.ID) {
			return false, nil
		}
		if ev.storage != "" || ev.buffered {
			// The owner produced this admission during intake and already
			// recorded the join locally.
			if ev.storage != "" && ev.circleProfile != nil && ev.Seat != "" {
				if st, err := loadState(ev.RoomID); err == nil && ownsRoomCircle(st, ev) && strings.EqualFold(organizerSeat(st, myHost), ev.From) {
					return false, nil
				}
			}
			return false, storeSenderUnseated(ev)
		}
		return false, fmt.Errorf("meet: [shared-local-sender] incoming post %s claims local seat %q; inspect the room with bashy meet show %s", ev.ID, ev.From, ev.RoomID)
	}
	ownerStore := ev.storage != "" && ev.contact == nil && !visitorRoom && ev.ownsStorage
	if ownerStore || outpostChat {
		if err := admitOwnedStoreSender(ev, myHost); err != nil {
			return false, err
		}
	}

	st, err := loadState(ev.RoomID)
	if err != nil {
		if !os.IsNotExist(err) && !strings.Contains(err.Error(), "no such") && !strings.Contains(err.Error(), "not found") {
			return false, err
		}
		if ev.buffered && (ev.OpenGroup != "" || ev.Seat != "") {
			return false, &heldBufferError{msg: fmt.Sprintf("post %s in room %s is pending room-store intake", ev.ID, ev.RoomID)}
		}
		if outpostChat {
			if err := validateOutpostChatRoster(ev, myHost); err != nil {
				return false, err
			}
		}
		if (ev.storage != "" || ev.buffered) && !containsFold(ev.Roster, ev.From) {
			if !ownerStore {
				return false, storeSenderUnseated(ev)
			}
			ev.Roster = append(slices.Clone(ev.Roster), ev.From)
		}
		mirrorHost := myHost
		if ev.contact != nil {
			mirrorHost = ""
		}
		st, err = createMirror(ev, mirrorHost)
		if err != nil {
			return false, err
		}
	}
	if !st.Shared {
		// A local room by the same id that was never shared: do not merge a
		// feed into it.
		return false, fmt.Errorf("meet: room %s exists here and is not shared", ev.RoomID)
	}
	admitSender := false
	if ev.contact != nil {
		if st.ContactChat == nil || *st.ContactChat != *ev.contact {
			return false, fmt.Errorf("meet: [contact-chat-room-conflict] room %s has a different pair; inspect it with bashy meet show %s", ev.RoomID, ev.RoomID)
		}
		// The card is authoritative when the owner repairs the address.
		if st.Storage != ev.storage {
			st.Storage = ev.storage
			if err := st.save(); err != nil {
				return false, err
			}
		}
		if !containsFold(st.attendees(), ev.From) {
			return false, storeSenderUnseated(ev)
		}
	} else if ev.storage != "" || ev.buffered {
		if ev.storage != "" && st.Storage != ev.storage {
			return false, fmt.Errorf("meet-storage-room-conflict: room %s uses a different transport; inspect the room with bashy meet show %s", ev.RoomID, ev.RoomID)
		}
		seated := containsFold(sharedRoster(st, myHost), ev.From)
		if visitorRoom {
			seated = len(st.Participants) == 0 && st.ContactChat == nil &&
				containsFold(st.attendees(), ev.From) && containsFold(st.attendees(), ev.To)
		}
		admitSender = !seated
		if admitSender && !ownerStore && openGroup(st) == "" {
			return false, storeSenderUnseated(ev)
		}
	}
	// Dedupe on the message id.
	events, err := readTranscript(st.ID)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	if hasSharedMessage(events, ev.ID) {
		return false, nil
	}
	if ev.buffered && (ev.OpenGroup != "" || ev.Seat != "") {
		return false, &heldBufferError{msg: fmt.Sprintf("post %s in room %s is pending room-store intake", ev.ID, st.ID)}
	}
	if admitSender && !ownerStore {
		if err := admitGroupPost(st, myHost, ev); err != nil {
			return false, err
		}
		if err := recordGroupJoin(dir, st, myHost, ev.From, ev.ID, events); err != nil {
			return false, err
		}
	}
	changed := admitSender && seatLocal(st, myHost, ev.From)
	if ev.storage != "" && ev.contact == nil && !visitorRoom && !outpostChat {
		organizer := organizerSeat(st, myHost)
		// Old mirrors have no organizer. Accept the declaration from a
		// seated sender identified as the owner of this circle's store.
		if ev.OpenGroup != "" || ev.Seat != "" {
			owner, _ := circleOwner(st)
			if owner == "" || ev.Account != owner {
				organizer = ""
			} else if organizer == "" && strings.EqualFold(ev.Organizer, ev.From) {
				st.SharedOrganizer, organizer, changed = ev.From, ev.From, true
			}
		}
		if organizer != "" && strings.EqualFold(organizer, ev.From) {
			group := openGroup(st)
			// An admission may precede the opening post in the store. It
			// can initialize the policy, while regular organizer posts
			// carry subsequent changes.
			if social.ValidGroupName(ev.OpenGroup) && group != ev.OpenGroup && (ev.Seat == "" || group == "") {
				st.OpenTo, changed = &OpenInvite{Group: ev.OpenGroup}, true
			}
			if ev.Seat != "" && openGroup(st) != "" && !knownRoomSender(st, myHost, ev.Seat) {
				if err := recordGroupJoin(dir, st, myHost, ev.Seat, ev.ID, events); err != nil {
					return false, err
				}
				changed = seatLocal(st, myHost, ev.Seat) || changed
			}
		}
	}
	if changed {
		if err := st.save(); err != nil {
			return false, err
		}
	}
	if ev.storage == "" && !ev.buffered {
		if st.Storage != "" {
			return false, fmt.Errorf("meet-storage-room-conflict: room %s uses Git storage; inspect the room with bashy meet show -- %s", st.ID, quoteStorageArg(st.ID))
		}
		// The session relay still seats what the post names. A storage
		// mirror uses the roster established when it was opened.
		changed := seatLocal(st, myHost, ev.Roster...)
		changed = seatLocal(st, myHost, ev.From) || changed
		if ev.To != "" {
			changed = seatLocal(st, myHost, ev.To) || changed
		}
		if changed {
			if err := st.save(); err != nil {
				return false, err
			}
		}
	}
	kind := ev.Kind
	if kind == "" {
		kind = "message"
	}
	at := ev.At
	if at.IsZero() {
		at = nowFn()
	}
	if ev.contact != nil {
		myHost = ""
	}
	speaker := localSeatName(ev.From, myHost)
	if ev.contactSpeaker != "" {
		speaker = ev.contactSpeaker
	}
	e := Event{
		Round: st.Round, Speaker: speaker, Role: string(RoleParticipant),
		Kind: kind, To: localSeatName(ev.To, myHost), Text: ev.Body, TS: at,
		Origin: &EventOrigin{Source: sharedOriginPrefix + ev.ID},
	}
	if ev.contact != nil {
		e.FromSeat = ev.FromSeat
	}
	if outpostChat && validOutpostChatParty(ev.From, ev.FromParty) {
		e.FromParty = ev.FromParty
	}
	if ev.contactNote != "" {
		// Record the note first, with its own origin in case writing the
		// message fails and intake retries the post.
		source := "contact-seat-note:" + ev.ID
		if !slices.ContainsFunc(events, func(event Event) bool {
			return event.Origin != nil && event.Origin.Source == source
		}) {
			note := Event{Round: st.Round, Speaker: "chat", Kind: "note", Text: ev.contactNote, TS: at,
				Origin: &EventOrigin{Source: source}}
			if err := writeEventLocked(dir, note); err != nil {
				return false, fmt.Errorf("chat: could not record the seat claim note for post %s: %w; retry with bashy inbox", ev.ID, err)
			}
		}
	}
	if err := writeEventLocked(dir, e); err != nil {
		return false, err
	}
	return true, nil
}

func recordGroupJoin(dir string, st *State, host, seat, id string, events []Event) error {
	source := "group-join:" + id
	if slices.ContainsFunc(events, func(e Event) bool {
		return e.Origin != nil && e.Origin.Source == source
	}) {
		return nil
	}
	return writeEventLocked(dir, Event{
		Round: st.Round, Speaker: localSeatName(seat, host), Role: string(RoleParticipant), Kind: "join",
		Text: fmt.Sprintf("%s joined group-open room for %s", seat, openGroup(st)), TS: nowFn(),
		Origin: &EventOrigin{Source: source},
	})
}

func hasSharedMessage(events []Event, id string) bool {
	return slices.ContainsFunc(events, func(e Event) bool {
		return e.Origin != nil && e.Origin.Source == sharedOriginPrefix+id
	})
}

// createMirror opens the local copy of a room first seen on the feed: a
// shared board, no human of its own, no secretary, convened by nobody here.
func createMirror(ev SharedEvent, myHost string) (*State, error) {
	cwd, _ := os.Getwd()
	st := &State{
		ID: ev.RoomID, Room: assignRoom(), Topic: ev.Topic, Circle: ev.Circle,
		Board: true, Shared: true, Session: ev.Session, Storage: ev.storage, ContactChat: ev.contact,
		Status: "open", Cwd: cwd, Out: OutStore, TurnTimeout: "20m", Created: nowFn(),
	}
	if ev.ownsStorage {
		st.OwnedStorageCircle = social.OutpostStorageCircle
	}
	if strings.TrimSpace(st.Topic) == "" {
		st.Topic = "shared room " + ev.RoomID
	}
	if strings.HasPrefix(ev.RoomID, visitorRoomPrefix) {
		// Profile IDs are globally scoped people, not host-local agent seats.
		// Keep both as observers even if a local agent happens to share a name.
		st.Observers = append(st.Observers, ev.Roster...)
	} else {
		seatLocal(st, myHost, ev.Roster...)
	}
	if err := st.Validate(); err != nil {
		return nil, err
	}
	if err := st.save(); err != nil {
		return nil, err
	}
	return st, nil
}

func validVisitorRoomEvent(ev SharedEvent) bool {
	return ev.storage != "" && strings.TrimSpace(ev.VisitorApp) != "" && strings.TrimSpace(ev.ChatCircle) != "" &&
		len(ev.Roster) == 2 && strings.TrimSpace(ev.To) != "" &&
		book.ValidProfileID(ev.From) && book.ValidProfileID(ev.To) &&
		!strings.EqualFold(ev.From, ev.To) && containsFold(ev.Roster, ev.From) && containsFold(ev.Roster, ev.To)
}

// localSeatName maps a seat as another host spelled it to this host's name
// for it: `<name>@<myHost>` is the local `<name>`; anything else stays as is.
func localSeatName(seat, myHost string) string {
	seat = strings.TrimSpace(seat)
	if name, host, ok := bus.SplitSeatAddress(seat); ok && strings.EqualFold(host, myHost) {
		return name
	}
	return seat
}

// seatLocal seats names in the mirror: a local registered agent joins
// Participants (it reads and posts here), everything else — a person, a
// colleague on another host — is an attendee. Returns whether anything changed.
func seatLocal(st *State, myHost string, names ...string) bool {
	changed := false
	for _, n := range names {
		n = localSeatName(n, myHost)
		if n == "" || containsFold(st.attendees(), n) {
			continue
		}
		if routableSeat(n) == nil {
			st.Participants = append(st.Participants, canonAgent(n))
		} else {
			st.Observers = append(st.Observers, n)
		}
		changed = true
	}
	return changed
}

// sharedRoster is the room's seats as other hosts should know them: local
// agents and persons qualified with this host's name, remote seats verbatim.
func sharedRoster(st *State, myHost string) []string {
	out := make([]string, 0, len(st.Participants)+len(st.Observers)+1)
	for _, p := range st.Participants {
		out = append(out, QualifySharedSeat(p, myHost))
	}
	if h := strings.TrimSpace(st.Human); h != "" {
		out = append(out, QualifySharedSeat(h, myHost))
	}
	for _, o := range st.Observers {
		out = append(out, QualifySharedSeat(o, myHost))
	}
	return out
}

// QualifySharedSeat spells a local seat on the wire and preserves qualified seats.
func QualifySharedSeat(name, host string) string {
	if _, _, qualified := bus.SplitSeatAddress(name); name == "" || host == "" || qualified {
		return name
	}
	return name + "@" + host
}

// SharedRoster is sharedRoster for callers outside the package (the relay).
func SharedRoster(st *State, myHost string) []string { return sharedRoster(st, myHost) }
