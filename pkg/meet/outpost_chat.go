package meet

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/social"
)

const outpostChatPrefix = "outpost-chat-"

// SendOutpostChat publishes a message in the shared room for this pair.
// The sorted pair gives both outposts the same room even on simultaneous
// first sends. The Git store gets the message before the local mirror.
func SendOutpostChat(ctx context.Context, speaker string, route bus.RemoteRoute, text string) (string, error) {
	if err := bus.ValidateCoordinationBody(text); err != nil || strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("chat: [invalid-message] send 1 to %d bytes of non-blank UTF-8 with bashy chat send NAME TEXT", bus.MaxCoordinationBodyBytes)
	}
	host := principal.DefaultEnv().PairedName
	from := QualifySharedSeat(speaker, host)
	if _, fromHost, ok := bus.SplitSeatAddress(from); !ok || host == "" || !strings.EqualFold(host, fromHost) {
		return "", fmt.Errorf("chat: local speaker %q has no paired seat; check bashy whoami and outpost peers status", speaker)
	}
	if !route.Owned || !bus.IsRemoteAddress(route.Participant) {
		return "", fmt.Errorf("chat: %q is not a seat on another owned outpost; check outpost peers status", route.Participant)
	}
	store, err := contacts.CircleStorage(ctx, social.OutpostStorageCircle)
	if err != nil {
		return "", err
	}
	roster := []string{from, route.Participant}
	id := outpostChatID(roster)
	if st, err := loadState(id); err == nil {
		if !st.Shared || st.Storage != store || st.ContactChat != nil || st.Status != "open" {
			return "", fmt.Errorf("chat: room %s conflicts with the paired conversation; inspect it with bashy meet show %s", id, id)
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("chat: could not load room %s: %w; inspect it with bashy meet show %s", id, err, id)
	}
	msg := SharedEvent{
		ID: bus.NewPostID(), RoomID: id, Topic: "Chat: " + strings.Join(roster, ", "),
		Roster: roster, From: from, Kind: "message", Body: bus.RedactCrossHostBody(text), At: nowFn(),
		storage: store, ownsStorage: true,
	}
	if err := putSharedStorage(ctx, store, msg); err != nil {
		return "", err
	}
	if _, err := deliverShared(msg, host, true); err != nil {
		return id, fmt.Errorf("chat: post %s is in the store but the local room could not be updated: %w; inspect the local room with bashy meet show %s", msg.ID, err, id)
	}
	return id, nil
}

func outpostChatID(roster []string) string {
	seats := make([]string, len(roster))
	for i, seat := range roster {
		seats[i] = strings.Map(func(r rune) rune {
			// EqualFold uses simple Unicode folding. Select the same lowercase
			// representative throughout the fold cycle, preserving ASCII IDs.
			canonical := r
			for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
				if unicode.IsLower(next) && !unicode.IsLower(canonical) ||
					unicode.IsLower(next) == unicode.IsLower(canonical) && next < canonical {
					canonical = next
				}
			}
			return canonical
		}, seat)
	}
	slices.Sort(seats)
	return outpostChatPrefix + chatHash(seats...)
}

func validateOutpostChatRoster(ev SharedEvent, myHost string) error {
	if len(ev.Roster) != 2 || !containsFold(ev.Roster, ev.From) || ev.RoomID != outpostChatID(ev.Roster) {
		return fmt.Errorf("meet: room %s has an invalid outpost chat pair; inspect the file with %s --file %s",
			ev.RoomID, social.VerifyStorageFix(ev.storage), quoteStorageArg(storeMessagePath(ev.RoomID, ev.ID)))
	}
	_, senderHost, _ := bus.SplitSeatAddress(ev.From)
	for _, seat := range ev.Roster {
		_, host, _ := bus.SplitSeatAddress(seat)
		if !strings.EqualFold(seat, ev.From) && !strings.EqualFold(host, senderHost) {
			peer := ev
			peer.From = seat
			return admitOwnedStoreSender(peer, myHost)
		}
	}
	return fmt.Errorf("meet: room %s has no seat on another outpost; inspect the file with %s --file %s",
		ev.RoomID, social.VerifyStorageFix(ev.storage), quoteStorageArg(storeMessagePath(ev.RoomID, ev.ID)))
}

// OutpostChats reads the local mirrors. A filtered read matches the original
// peer's seat, or a seat subsequently admitted to the room.
func OutpostChats(peer string, read bool) ([]ContactChatRoom, error) {
	states, err := listSessions()
	if err != nil {
		return nil, err
	}
	host := storageHost()
	var rooms []ContactChatRoom
	for _, st := range states {
		if !strings.HasPrefix(st.ID, outpostChatPrefix) || !st.Shared || st.Storage == "" || st.ContactChat != nil {
			continue
		}
		roster := sharedRoster(st, host)
		if peer != "" && !containsFold(roster, peer) {
			continue
		}
		room := ContactChatRoom{ID: st.ID, Contact: strings.Join(roster, ", "), Circle: social.OutpostStorageCircle}
		if read {
			room.Events, err = readRoomTranscript(st.ID)
			if err != nil {
				return nil, err
			}
		}
		rooms = append(rooms, room)
	}
	return rooms, nil
}
