package meet

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/social"
)

const (
	clientProfile     = "11111111-1111-4111-8111-111111111111"
	contractorProfile = "22222222-2222-4222-8222-222222222222"
	partnerCircle     = clientProfile + "/partner"
	partnerStore      = "https://store.example.invalid/partner.git"
)

func contactEvent(id string) SharedEvent {
	c := contactChat{Self: clientProfile, Peer: contractorProfile, Circle: partnerCircle}
	return SharedEvent{
		ID: id, RoomID: c.roomID(), Topic: "Chat with " + contractorProfile,
		ChatCircle: partnerCircle, Roster: c.roster(), From: clientProfile,
		FromSeat: "agent@client-box", Kind: "message", Body: "hello contractor", At: time.Now().UTC(),
	}
}

// A contact chat goes on the wire from the sending outpost's agent seat to
// the person's seat, under the owner-qualified circle.
func TestContactChatBufferPostUsesMachineSenderAndPersonRecipient(t *testing.T) {
	hub, client := startFakeBuffer(t)
	useBuffer(t, client)
	if attempted, err := postToBuffer(context.Background(), contactEvent("c-wire")); !attempted || err != nil {
		t.Fatalf("postToBuffer: attempted=%v err=%v", attempted, err)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	posts := hub.posts[partnerCircle]
	if len(posts) != 1 {
		t.Fatalf("posts by circle = %v, want one under %q", hub.posts, partnerCircle)
	}
	if p := posts[0]; p.From != "agent@client-box" || len(p.To) != 1 || p.To[0] != "human@"+contractorProfile {
		t.Fatalf("wire post from=%q to=%v", p.From, p.To)
	}
	unpaired := contactEvent("c-unpaired")
	unpaired.FromSeat = ""
	if got := bufferSender(unpaired); got != "human@"+clientProfile {
		t.Fatalf("unpaired sender = %q, want the person's seat", got)
	}
}

// The contractor's outpost reads the person's seat in the client's circle,
// opens the conversation on the first message, and attributes it to the seat
// the hub bound, not to a seat claimed in the envelope.
func TestContactChatBufferIntakeOpensRoomForFirstMessage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASHY_MEET_DIR", filepath.Join(root, "meet"))
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	fleettest.Ring(t)
	_, client := startFakeBuffer(t)
	useBuffer(t, client)
	ctx := context.Background()

	ev := contactEvent("c-first")
	ev.FromSeat = "forged@contractor-box"
	raw, _ := json.Marshal(ev)
	if _, err := client.Post(ctx, partnerCircle, chatbuffer.Post{
		Room: ev.RoomID, ID: ev.ID, From: "agent@client-box", To: []string{"human@" + contractorProfile}, Body: ev.Body, Envelope: raw,
	}); err != nil {
		t.Fatal(err)
	}
	m := chatMembership{
		self: social.Profile{ID: contractorProfile},
		book: book.Book{
			Members:      map[string]string{clientProfile: "client@example.invalid"},
			CircleOwners: map[string]bool{clientProfile: true},
			Cards: map[string]social.View{clientProfile: {
				ID: clientProfile, Card: social.Card{Links: []string{partnerStore + "#bashy-circle-storage=partner"}},
			}},
		},
	}
	membership := func() (chatMembership, error) { return m, nil }
	n, err := deliverFromBuffer(ctx, partnerCircle, "human@"+contractorProfile, false, membership)
	if err != nil || n != 1 {
		t.Fatalf("intake: n=%d err=%v", n, err)
	}
	st, err := loadState(ev.RoomID)
	if err != nil || st.ContactChat == nil || st.ContactChat.Circle != partnerCircle || st.Storage != partnerStore {
		t.Fatalf("room = %+v err=%v", st, err)
	}
	events, _ := readRoomTranscript(ev.RoomID)
	if len(events) != 1 || events[0].Text != "hello contractor" || events[0].FromSeat != "agent@client-box" {
		t.Fatalf("transcript = %+v", events)
	}
	if n, err := deliverFromBuffer(ctx, partnerCircle, "human@"+contractorProfile, false, membership); err != nil || n != 0 {
		t.Fatalf("second pass: n=%d err=%v, want nothing new", n, err)
	}
	stranger := m
	stranger.book = book.Book{}
	ev.ID = "c-stranger"
	raw, _ = json.Marshal(ev)
	if _, err := client.Post(ctx, partnerCircle, chatbuffer.Post{
		Room: ev.RoomID, ID: ev.ID, From: "agent@client-box", To: []string{"human@" + contractorProfile}, Body: ev.Body, Envelope: raw,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := deliverFromBuffer(ctx, partnerCircle, "human@"+contractorProfile, false, func() (chatMembership, error) { return stranger, nil }); err == nil {
		t.Fatal("a post from someone not in the contact book was filed")
	}
}
