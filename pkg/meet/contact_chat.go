package meet

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/social"
)

const contactChatPrefix = "chat-"

type contactChat struct {
	Self   string `json:"self"`
	Peer   string `json:"peer"`
	Circle string `json:"circle"`
}

func (c contactChat) roster() []string {
	roster := []string{c.Self, c.Peer}
	slices.Sort(roster)
	return roster
}

func (c contactChat) roomID() string {
	roster := c.roster()
	return contactChatPrefix + chatHash(c.Circle, roster[0], roster[1])
}

func chatHash(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

type chatMembership struct {
	self social.Profile
	book book.Book
}

func loadChatMembership(ctx context.Context) (chatMembership, error) {
	self, err := social.CircleStorageProfile(ctx)
	if err != nil {
		return chatMembership{}, fmt.Errorf("chat: [hub-storage-unreachable] could not read the paired profile: %w; check it with bashy profile show --json", err)
	}
	return chatMembershipForProfile(self)
}

func chatMembershipForProfile(self social.Profile) (chatMembership, error) {
	if !book.ValidProfileID(self.ID) {
		return chatMembership{}, fmt.Errorf("chat: [hub-storage-unreachable] paired profile has no valid ID; check it with bashy profile show --json")
	}
	cached, err := book.Load("", "")
	if err != nil {
		return chatMembership{}, fmt.Errorf("chat: [hub-storage-unreachable] could not read circle membership (%v); run bashy contacts sync", err)
	}
	return chatMembership{self, cached}, nil
}

// address checks that the peer belongs to the specific circle named by the
// message. An incoming membership is established by the selected owner's card.
func (m chatMembership) address(c contactChat) (string, error) {
	owner, circle, ok := strings.Cut(c.Circle, "/")
	if !ok || m.book.Members[c.Peer] == "" || c.Peer == c.Self {
		return "", chatNotInCircle(c.Peer)
	}
	if circle == social.OutpostStorageCircle {
		return "", chatNotInCircle(c.Peer)
	}
	if owner == c.Self && m.book.Circles[c.Peer] == circle && circle != "" {
		return social.OwnCircleStorage(m.self, circle)
	}
	if owner == c.Peer && m.book.CircleOwners[owner] {
		name, address, err := social.CircleStorageLink(m.book.Cards[owner].Card)
		if err != nil {
			return "", fmt.Errorf("chat: [hub-storage-unreachable] invalid storage link on %q; run bashy contacts sync", owner)
		}
		if address != "" && name == circle {
			return address, nil
		}
		return "", social.NoCircleStorage(c.Circle)
	}
	return "", chatNotInCircle(c.Peer)
}

func chatNotInCircle(peer string) error {
	return fmt.Errorf("chat: [recipient-not-in-circle] %q has no active circle for this conversation; run bashy fix-recipient-membership %s", peer, quoteStorageArg(peer))
}

func (m chatMembership) localSeat(c contactChat) string {
	_, circle, _ := strings.Cut(c.Circle, "/")
	audience := circle
	if !strings.HasPrefix(c.Circle, c.Self+"/") {
		audience = m.book.Circles[c.Peer]
	}
	card, ok := m.self.Cards[audience]
	if !ok {
		card = m.self.Cards[social.PublicAudience]
	}
	for _, agent := range card.Agents {
		if agent.Name == "@steward" {
			return "steward"
		}
	}
	if name := principal.DefaultEnv().LocalUser; name != "" {
		return name
	}
	return "anonymous"
}

func (m chatMembership) create(c contactChat, address string) (*State, error) {
	return createMirror(SharedEvent{
		RoomID: c.roomID(), Topic: "Chat with " + c.Peer,
		Roster: []string{m.localSeat(c), c.Peer + "@contact"}, storage: address, contact: &c,
	}, "")
}

// SendContactChat records a local event before publishing it. A send whose
// earlier attempt did not reach the store publishes that same event.
func SendContactChat(ctx context.Context, peer book.Recipient, text string) (string, error) {
	if err := bus.ValidateCoordinationBody(text); err != nil || strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("chat: [invalid-message] send 1 to %d bytes of non-blank UTF-8 with bashy chat send NAME TEXT", bus.MaxCoordinationBodyBytes)
	}
	m, err := loadChatMembership(ctx)
	if err != nil {
		return "", err
	}
	c, address, err := m.route(peer.ID)
	if err != nil {
		return "", err
	}
	host, _, _ := fleet.PairedOutpost()
	if host == "" {
		host = principal.DefaultEnv().PairedName
	}
	fromSeat := ""
	if host != "" {
		speaker, err := bus.ChatIdentity()
		if err != nil {
			return "", err
		}
		seat := QualifySharedSeat(speaker, host)
		if _, seatHost, ok := bus.SplitSeatAddress(seat); ok && strings.EqualFold(seatHost, host) {
			fromSeat = seat
		}
	}
	st, event, err := m.recordChat(c, address, text, fromSeat)
	if err != nil {
		return "", fmt.Errorf("chat: [room-write-failed] %w; inspect the room store with bashy meet list", err)
	}
	// An event stays pending until the store has it. Sending the same text
	// again publishes the pending event instead of recording a second one;
	// once it is published, the same text is a new message.
	relayErr := relaySharedStorage(ctx, st, event)
	if err := setChatPending(st.ID, event.Origin.Source, relayErr != nil); err != nil && relayErr == nil {
		return st.ID, fmt.Errorf("chat: [room-write-failed] message sent, but its local send record was not updated (%w); inspect the room store with bashy meet show %s", err, st.ID)
	}
	return st.ID, relayErr
}

const chatPendingFile = "chat-pending.json"

// chatPending lists the origins of local events the store does not have yet.
func chatPending(room string) (map[string]bool, error) {
	dir, err := storeDir(room)
	if err != nil {
		return nil, err
	}
	pending := map[string]bool{}
	data, err := os.ReadFile(filepath.Join(dir, chatPendingFile))
	if os.IsNotExist(err) {
		return pending, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &pending); err != nil {
		return nil, err
	}
	return pending, nil
}

func setChatPending(room, origin string, waiting bool) error {
	dir, err := storeDir(room)
	if err != nil {
		return err
	}
	release, err := lockAppend(dir)
	if err != nil {
		return err
	}
	defer release()
	pending, err := chatPending(room)
	if err != nil {
		return err
	}
	if pending[origin] == waiting {
		return nil
	}
	if waiting {
		pending[origin] = true
	} else {
		delete(pending, origin)
	}
	data, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, chatPendingFile)
	if err := os.WriteFile(path+".tmp", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// Reuse an existing conversation when both sides have a membership (accepting
// an invitation can put the inviter in a local guest circle, too).
func (m chatMembership) route(peer string) (contactChat, string, error) {
	pair := contactChat{Self: m.self.ID, Peer: peer}
	var owned, incoming contactChat
	if circle := m.book.Circles[peer]; circle != "" {
		owned = pair
		owned.Circle = pair.Self + "/" + circle
	}
	if m.book.CircleOwners[peer] {
		incoming = pair
		circle, _, _ := social.CircleStorageLink(m.book.Cards[peer].Card)
		incoming.Circle = peer + "/" + circle
	}
	var firstErr error
	for _, c := range []contactChat{owned, incoming} {
		if c.Circle == "" {
			continue
		}
		st, err := loadState(c.roomID())
		if err != nil && !os.IsNotExist(err) {
			return c, "", fmt.Errorf("chat: [room-read-failed] %w; inspect the room store with bashy meet list", err)
		}
		if st != nil && st.ContactChat != nil && *st.ContactChat == c && st.Status == "open" {
			address, err := m.address(c)
			return c, address, err
		}
	}
	for _, c := range []contactChat{owned, incoming} {
		if c.Circle == "" {
			continue
		}
		address, err := m.address(c)
		if err == nil {
			return c, address, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if firstErr == nil {
		firstErr = chatNotInCircle(peer)
	}
	return pair, "", firstErr
}

func (m chatMembership) recordChat(c contactChat, address, text, fromSeat string) (*State, Event, error) {
	id := c.roomID()
	dir, err := storeDir(id)
	if err != nil {
		return nil, Event{}, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, Event{}, err
	}
	release, err := lockAppend(dir)
	if err != nil {
		return nil, Event{}, err
	}
	defer release()
	st, err := loadState(id)
	if os.IsNotExist(err) {
		st, err = m.create(c, address)
	}
	if err != nil {
		return nil, Event{}, err
	}
	if st.ContactChat == nil || *st.ContactChat != c || st.Status != "open" {
		return nil, Event{}, fmt.Errorf("room %s conflicts with this conversation; inspect it with bashy meet show %s", id, id)
	}
	if st.Storage != address {
		st.Storage = address
		if err := st.save(); err != nil {
			return nil, Event{}, err
		}
	}
	speaker := m.localSeat(c)
	from := fromSeat
	if from == "" {
		from = speaker
	}
	body := bus.RedactCrossHostSend(text, "chat", from, c.Peer)
	pending, err := chatPending(id)
	if err != nil {
		return nil, Event{}, err
	}
	if len(pending) != 0 {
		events, err := readRoomTranscript(id)
		if err != nil {
			return nil, Event{}, err
		}
		for _, event := range events {
			// Pending records created before seat attribution still retry by room speaker.
			if event.Origin != nil && pending[event.Origin.Source] && event.Speaker == speaker &&
				(event.FromSeat == "" || event.FromSeat == fromSeat) && event.Text == body {
				return st, event, nil
			}
		}
	}
	origin := sharedOriginPrefix + chatHash(id, c.Self, bus.NewPostID())
	if !containsFold(st.attendees(), speaker) {
		return nil, Event{}, fmt.Errorf("the local seat is missing from room %s; inspect it with bashy meet show %s", id, id)
	}
	event := Event{Speaker: speaker, FromSeat: fromSeat, Kind: "message", Role: string(RoleParticipant),
		Text: body, TS: nowFn(), Origin: &EventOrigin{Source: origin}}
	return st, event, writeEventLocked(dir, event)
}

// authorizeContactChat verifies the room id, pair and store before a post can
// open a mirror. A circle store contains conversations for other pairs too.
func (m chatMembership) authorizeContactChat(ev *SharedEvent, myHost string) (bool, error) {
	if !slices.Contains(ev.Roster, m.self.ID) {
		return false, nil
	}
	c := contactChat{Self: m.self.ID, Circle: ev.ChatCircle}
	for _, seat := range ev.Roster {
		if seat != c.Self {
			c.Peer = seat
		}
	}
	if len(ev.Roster) != 2 || !book.ValidProfileID(c.Peer) || c.roomID() != ev.RoomID ||
		!slices.Contains(ev.Roster, ev.From) || ev.To != "" {
		return false, storeSenderUnseated(*ev)
	}
	address, err := m.address(c)
	if ev.buffered {
		// The hub checked that sender and reader are in this circle; the
		// circle store only keeps history, so a missing store link does
		// not stop delivery. The local contact book must still know the peer.
		if m.book.Members[c.Peer] == "" {
			return false, chatNotInCircle(c.Peer)
		}
		ev.storage, err = address, nil
	}
	if err != nil {
		return false, err
	}
	if address != ev.storage {
		return false, fmt.Errorf("chat: [hub-storage-unreachable] room %s arrived from a different circle store; run %s", ev.RoomID, social.VerifyStorageFix(address))
	}
	fromSelf := ev.From == c.Self
	if ev.FromSeat != "" {
		_, host, ok := bus.SplitSeatAddress(ev.FromSeat)
		if !ok || strings.TrimSpace(ev.FromSeat) != ev.FromSeat {
			return false, fmt.Errorf("chat: post %s has an invalid originating seat %q; inspect it with %s --file %s",
				ev.ID, ev.FromSeat, social.VerifyStorageFix(address), quoteStorageArg(storeMessagePath(ev.RoomID, ev.ID)))
		}
		owned := strings.EqualFold(host, myHost)
		// A buffered seat is bound by the hub to the poster's own outpost,
		// and outpost names are unique, so a peer's post needs no lookup of
		// this account's outposts; only a claim to be this account does.
		if !owned && (fromSelf || !ev.buffered) {
			name, err := fleet.OwnedOutpost(host)
			if err != nil {
				return false, fmt.Errorf("chat: could not check outpost ownership for post %s: %w; run outpost peers status and retry bashy inbox", ev.ID, err)
			}
			owned = name != ""
		}
		if owned != fromSelf {
			cause := "claimed a seat on your own outpost"
			if fromSelf {
				cause = "claimed a seat outside your owned outposts"
			}
			ev.contactNote = fmt.Sprintf("chat: post %s %s; inspect it with %s --file %s",
				ev.ID, cause, social.VerifyStorageFix(address), quoteStorageArg(storeMessagePath(ev.RoomID, ev.ID)))
			ev.FromSeat = ""
		}
	}
	local, peer := m.localSeat(c), c.Peer+"@contact"
	if fromSelf {
		ev.contactSpeaker = c.Self + "@contact"
		ev.From = local
	} else {
		ev.From = peer
	}
	ev.Roster, ev.Topic, ev.contact = []string{local, peer}, "Chat with "+c.Peer, &c
	return true, nil
}

// ContactChats returns local room history for current contacts. A named read
// supplies a resolved profile id. The caller runs inbox intake before reading.
func ContactChats(peer string, read bool) ([]ContactChatRoom, error) {
	var rooms []ContactChatRoom
	states, err := listSessions()
	if err != nil {
		return nil, err
	}
	cached, err := book.Load("", "")
	if err != nil {
		return nil, err
	}
	for _, st := range states {
		c := st.ContactChat
		if c == nil || cached.Members[c.Peer] == "" || peer != "" && peer != c.Peer {
			continue
		}
		label := cached.Cards[c.Peer].Card.DisplayName
		if label == "" {
			label = c.Peer
		}
		room := ContactChatRoom{ID: st.ID, Contact: label, Circle: c.Circle}
		if read {
			room.Events, err = readRoomTranscript(st.ID)
			if err != nil {
				return nil, err
			}
			for i, event := range room.Events {
				if event.FromSeat != "" {
					room.Events[i].Speaker = event.FromSeat
				}
			}
		}
		rooms = append(rooms, room)
	}
	return rooms, nil
}

type ContactChatRoom struct {
	ID, Contact, Circle string
	Events              []Event
}
