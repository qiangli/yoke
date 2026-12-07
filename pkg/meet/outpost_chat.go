package meet

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social"
)

func init() { bus.SendOwnerRoom = SendOutpostChat }

const outpostChatPrefix = "outpost-chat-"

// SendOutpostChat publishes a message in the shared room for this pair.
// The sorted pair gives both outposts the same room even on simultaneous
// first sends. The Git store gets the message before the local mirror.
func SendOutpostChat(ctx context.Context, speaker string, route bus.RemoteRoute, text string) (string, error) {
	if err := bus.ValidateCoordinationBody(text); err != nil || strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("chat: [invalid-message] send 1 to %d bytes of non-blank UTF-8 with bashy chat send NAME TEXT", bus.MaxCoordinationBodyBytes)
	}
	host, store, profileID, err := social.OwnerCircleStorageProfile(ctx)
	if err != nil {
		return "", err
	}
	from := QualifySharedSeat(speaker, host)
	_, fromHost, qualified := bus.SplitSeatAddress(from)
	if !qualified || !(strings.EqualFold(fromHost, host) || strings.EqualFold(fromHost, profileID)) {
		return "", fmt.Errorf("chat: local speaker %q has no paired seat; check bashy whoami and outpost peers status", speaker)
	}
	if _, peerHost, ok := bus.SplitSeatAddress(route.Participant); !route.Owned || !ok || strings.EqualFold(from, route.Participant) || strings.EqualFold(host, peerHost) && strings.EqualFold(host, fromHost) {
		return "", fmt.Errorf("chat: %q is not a seat on another owned outpost; check outpost peers status", route.Participant)
	}
	roster := []string{from, route.Participant}
	id := outpostChatID(roster)
	if st, err := loadState(id); err == nil {
		if !st.Shared || st.Storage != store || st.ContactChat != nil || st.Status != "open" {
			return "", fmt.Errorf("chat: room %s conflicts with the paired conversation; inspect it with bashy meet show %s", id, id)
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("chat: could not load room %s: %w; inspect it with bashy meet show %s", id, err, id)
	} else if existing, err := outpostChatReplyRoster(store, host, from, route.Participant); err != nil {
		return "", err
	} else if existing != nil {
		roster, from = existing, existing[0]
		id = outpostChatID(roster)
	}
	msg := SharedEvent{
		ID: bus.NewPostID(), RoomID: id, Topic: "Chat: " + strings.Join(roster, ", "),
		Roster: roster, From: from, Kind: "message", Body: bus.RedactCrossHostSend(text, "peer", from, route.Participant), At: nowFn(),
		storage: store, ownsStorage: true, ownerProfileID: profileID,
	}
	if party := bus.SenderParty(speaker); party != nil {
		msg.FromParty = &bus.Party{UUID: party.UUID, Label: party.Label}
	}
	if err := putSharedStorage(ctx, store, msg); err != nil {
		return "", err
	}
	if _, err := deliverShared(msg, host, true); err != nil {
		return id, fmt.Errorf("chat: post %s is in the store but the local room could not be updated: %w; inspect the local room with bashy meet show %s", msg.ID, err, id)
	}
	return id, nil
}

func isOutpostChat(st *State) bool {
	return strings.HasPrefix(st.ID, outpostChatPrefix) && st.Shared && st.Storage != "" && st.ContactChat == nil
}

// Reuse the wire roster because the original spelling of the pair is part of
// the room ID. Return the local seat first so it can author the reply.
func outpostChatReplyRoster(store, host, from, peer string) ([]string, error) {
	states, err := listSessions()
	if err != nil {
		return nil, fmt.Errorf("chat: could not list existing outpost rooms (%w); check bashy meet list", err)
	}
	var match []string
	for _, st := range states {
		if !isOutpostChat(st) || st.Storage != store || st.Status != "open" {
			continue
		}
		roster := sharedRoster(st, host)
		if len(roster) != 2 || st.ID != outpostChatID(roster) {
			continue
		}
		if _, seatHost, _ := bus.SplitSeatAddress(roster[0]); !strings.EqualFold(seatHost, host) {
			roster[0], roster[1] = roster[1], roster[0]
		}
		if !sameOutpostChatHost(roster[0], from) || !sameOutpostChatHost(roster[1], peer) {
			continue
		}
		events, err := readRoomTranscript(st.ID)
		if err != nil {
			return nil, fmt.Errorf("chat: could not read room %s to resolve its seats (%w); inspect it with bashy meet show %s", st.ID, err, st.ID)
		}
		local, err := outpostChatSeatMatches(roster[0], from, host, events)
		if err != nil {
			return nil, err
		}
		remote, err := outpostChatSeatMatches(roster[1], peer, host, events)
		if err != nil {
			return nil, err
		}
		if !local || !remote {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("chat: %q matches more than one conversation with %q; inspect the rooms with bashy chat list and use the exact roster address", peer, from)
		}
		match = roster
	}
	return match, nil
}

func sameOutpostChatHost(a, b string) bool {
	_, aHost, aOK := bus.SplitSeatAddress(a)
	_, bHost, bOK := bus.SplitSeatAddress(b)
	return aOK && bOK && strings.EqualFold(aHost, bHost)
}

func validOutpostChatParty(seat string, party *bus.Party) bool {
	if party == nil {
		return false
	}
	name, _, ok := bus.SplitSeatAddress(seat)
	id, err := fleet.ParseInstanceUUID(party.UUID)
	if !ok || err != nil {
		return false
	}
	if seatID, explicit := bus.ExplicitInstanceID(name); explicit {
		return id == seatID
	}
	return strings.EqualFold(name, party.Label)
}

func outpostChatDisplaySpeaker(event Event, host string) string {
	seat := QualifySharedSeat(event.Speaker, host)
	name, seatHost, qualified := bus.SplitSeatAddress(seat)
	if !qualified {
		return event.Speaker
	}
	id, explicit := bus.ExplicitInstanceID(name)
	hasParty := validOutpostChatParty(seat, event.FromParty)
	if !explicit && !hasParty {
		return event.Speaker
	}
	var label string
	if strings.EqualFold(seatHost, host) {
		if !explicit {
			id = event.FromParty.UUID
		}
		if inst, err := bus.InstanceStoreFn().Get(id); err == nil && inst.Active() {
			label = inst.Label
		}
	} else if hasParty {
		// The sender's outpost carries its instance identity on the event.
		// The reader's instance store only describes its own outpost.
		label = event.FromParty.Label
	}
	if display := label + "@" + seatHost; label != "" {
		if _, _, ok := bus.SplitSeatAddress(display); ok {
			return display
		}
	}
	return event.Speaker
}

func outpostChatSeatMatches(seat, target, host string, events []Event) (bool, error) {
	if strings.EqualFold(seat, target) {
		return true, nil
	}
	if !sameOutpostChatHost(seat, target) {
		return false, nil
	}
	seatName, seatHost, _ := bus.SplitSeatAddress(seat)
	targetName, _, _ := bus.SplitSeatAddress(target)
	seatID, seatExplicit := bus.ExplicitInstanceID(seatName)
	targetID, targetExplicit := bus.ExplicitInstanceID(targetName)
	if seatExplicit && targetExplicit {
		return seatID == targetID, nil
	}
	// Remote instance records are host-local. Match against the most recent
	// identity sent by this roster seat, keeping the outpost in the comparison.
	for i := len(events) - 1; i >= 0; i-- {
		event := events[i]
		if event.FromParty != nil && strings.EqualFold(seat, QualifySharedSeat(event.Speaker, host)) {
			return validOutpostChatParty(target, event.FromParty), nil
		}
	}
	// A first reply may be from a local instance that was rostered by its
	// label before the remote outpost knew its UUID.
	if strings.EqualFold(seatHost, host) && seatExplicit != targetExplicit {
		label, id := seatName, targetID
		if seatExplicit {
			label, id = targetName, seatID
		}
		inst, found, err := bus.ResolveLiveInstanceByLabel(label)
		return found && inst.UUID == id, err
	}
	return false, nil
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
			ev.RoomID, social.VerifyOwnerStorage, quoteStorageArg(storeMessagePath(ev.RoomID, ev.ID)))
	}
	_, senderHost, _ := bus.SplitSeatAddress(ev.From)
	isAccountPair := strings.EqualFold(senderHost, ev.ownerProfileID) && ev.ownerProfileID != ""
	for _, seat := range ev.Roster {
		_, host, _ := bus.SplitSeatAddress(seat)
		if !strings.EqualFold(seat, ev.From) && (!strings.EqualFold(host, senderHost) || isAccountPair) {
			peer := ev
			peer.From = seat
			return admitOwnedStoreSender(peer, myHost)
		}
	}
	return fmt.Errorf("meet: room %s has no seat on another outpost; inspect the file with %s --file %s",
		ev.RoomID, social.VerifyOwnerStorage, quoteStorageArg(storeMessagePath(ev.RoomID, ev.ID)))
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
		if !isOutpostChat(st) {
			continue
		}
		roster := sharedRoster(st, host)
		exact := peer == "" || containsFold(roster, peer)
		if !exact && !slices.ContainsFunc(roster, func(seat string) bool { return sameOutpostChatHost(seat, peer) }) {
			continue
		}
		room := ContactChatRoom{ID: st.ID, Contact: strings.Join(roster, ", "), Circle: social.OutpostStorageCircle}
		if read || !exact {
			events, err := readRoomTranscript(st.ID)
			if err != nil {
				return nil, err
			}
			for _, seat := range roster {
				if exact {
					break
				}
				exact, err = outpostChatSeatMatches(seat, peer, host, events)
				if err != nil {
					return nil, err
				}
			}
			if !exact {
				continue
			}
			if read {
				for i := range events {
					events[i].Speaker = outpostChatDisplaySpeaker(events[i], host)
				}
				room.Events = events
			}
		}
		rooms = append(rooms, room)
	}
	return rooms, nil
}
