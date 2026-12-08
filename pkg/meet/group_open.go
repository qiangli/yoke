package meet

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social"
)

func openGroup(st *State) string {
	if st != nil && st.OpenTo != nil && st.Storage != "" && st.Circle != "" {
		return st.OpenTo.Group
	}
	return ""
}

// circleOwner ties the reverse membership to the circle card that
// advertises this room's store.
func circleOwner(st *State) (id, email string) {
	cached, err := book.Load("", "")
	if err != nil {
		return "", ""
	}
	for candidate, addressEmail := range cached.Members {
		if cached.CircleOwners[candidate] && addressEmail != "" {
			circle, address, err := social.CircleStorageLink(cached.Cards[candidate].Card)
			if err == nil && circle == st.Circle && address == st.Storage {
				if id != "" {
					return "", ""
				}
				id, email = candidate, addressEmail
			}
		}
	}
	return id, email
}

func canQueueGroupPost(st *State, who string) bool {
	if _, host, qualified := bus.SplitSeatAddress(who); qualified && !strings.EqualFold(host, storageHost()) {
		return false
	}
	_, owner := circleOwner(st)
	base, token, _ := fleet.ResolveSocialAccount("", "")
	if owner == "" || token == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ok, err := (&social.Client{BaseURL: base, Token: token}).IsMemberOf(ctx, owner)
	return err == nil && ok
}

// checkGroupOrganizer ensures the room can publish a decision from its
// organizer seat using the account that owns the circle.
func checkGroupOrganizer(st *State, actor string) error {
	host := storageHost()
	organizer := organizerSeat(st, host)
	local := localSeatName(organizer, host)
	if organizer == "" || local == organizer || !strings.EqualFold(canonAgent(local), canonAgent(actor)) {
		return fmt.Errorf("meet: only the circle owner's organizer seat can open room %s to a group", st.ID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	profile, err := social.CircleStorageProfile(ctx)
	if err != nil {
		return fmt.Errorf("meet: verify the circle owner's profile with bashy profile show --json: %w", err)
	}
	if address, err := social.OwnCircleStorage(profile, st.Circle); err != nil || address != st.Storage {
		return fmt.Errorf("meet: open room %s to a group from the owner of circle %s", st.ID, st.Circle)
	}
	return nil
}

// organizerSeat is the wire address. Mirrors remember the organizer without
// changing the local initiator used by room management.
func organizerSeat(st *State, host string) string {
	if st.SharedOrganizer != "" {
		return st.SharedOrganizer
	}
	organizer := st.initiatorName()
	if organizer == "" {
		organizer = st.Human
	}
	return QualifySharedSeat(organizer, host)
}

type groupPostHeld struct{ cause string }

func (e *groupPostHeld) Error() string { return e.cause }

func pendingGroupPost(st *State, ev SharedEvent) error {
	return &groupPostHeld{fmt.Sprintf("post %s in room %s from %q is pending admission by the circle owner for group %s", ev.ID, st.ID, ev.From, openGroup(st))}
}

func ownsRoomCircle(st *State, ev SharedEvent) bool {
	if ev.circleProfile == nil || ev.publishAdmission == nil {
		return false
	}
	address, err := social.OwnCircleStorage(*ev.circleProfile, st.Circle)
	return err == nil && address == st.Storage
}

// admitGroupPost runs only on intake from the circle owner's linked store
// and on the organizer's host. Publish first so a failed send leaves both
// the local roster and the store cursor available for retry.
func admitGroupPost(st *State, host string, ev SharedEvent) error {
	organizer := organizerSeat(st, host)
	if !ownsRoomCircle(st, ev) || organizer == "" || localSeatName(organizer, host) == organizer {
		return pendingGroupPost(st, ev)
	}
	group := openGroup(st)
	email := groupSenderEmail(ev)
	admitted := false
	if GroupMember != nil {
		admitted = GroupMember(st.Circle, group, ev.From)
	} else if email != "" {
		var err error
		admitted, err = ownerGroupMember(ev.circleProfile.ID, st.Circle, group, email)
		if err != nil {
			return &groupPostHeld{fmt.Sprintf("%v: group membership check failed: %v; check the circle owner's account with `bashy group ls %s`", pendingGroupPost(st, ev), err, group)}
		}
	}
	if !admitted {
		if email == "" {
			email = "EMAIL"
		}
		return &groupPostHeld{fmt.Sprintf("post %s in room %s held: %q is not an active member of group %s; fix: a seated member runs `bashy meet invite %s %s`, or the circle owner runs `bashy group add %s %s`",
			ev.ID, st.ID, ev.From, group, st.ID, quoteStorageArg(ev.From), group, quoteStorageArg(email))}
	}
	return ev.publishAdmission(SharedEvent{
		// The stable ID deduplicates a retry if the store accepted the
		// admission and the local transcript or roster write failed.
		// It also sorts ahead of the original post in the Git intake.
		ID: "0-admit-" + chatHash(st.ID, ev.ID), RoomID: st.ID, Topic: st.Topic,
		Circle: st.Circle, Roster: sharedRoster(st, host), From: organizer,
		Organizer: organizer, Account: ev.circleProfile.ID, OpenGroup: group, Seat: ev.From,
		Kind: "message", Body: fmt.Sprintf("Admitted %s to group %s", ev.From, group), At: ev.At,
	})
}

// The host connector can read its profile and reverse memberships, but
// listing groups requires the account credential used by bashy group ls.
func ownerGroupMember(owner, circle, group, email string) (bool, error) {
	base, _, _ := fleet.ResolveSocialAccount("", "")
	account, err := fleet.NewGroupClient(base, "")
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := &social.Client{BaseURL: account.BaseURL, Token: account.Token}
	profile, err := client.GetSelf(ctx)
	if err != nil {
		return false, err
	}
	if profile.ID != owner {
		return false, fmt.Errorf("the group credential belongs to a different account")
	}
	return client.IsGroupCircleMember(ctx, circle, group, email)
}

// groupSenderEmail maps a profile to the owner's active contacts. A
// profile-less envelope can still name a known contact by its wire seat.
func groupSenderEmail(ev SharedEvent) string {
	cached, err := book.Load("", "")
	if err != nil {
		return ""
	}
	if ev.Account != "" {
		return cached.Members[ev.Account]
	}
	lookup := func(name string) string {
		if email := cached.Members[name]; email != "" {
			return email
		}
		if view, err := cached.Find(name); err == nil {
			return cached.Members[view.ID]
		}
		return ""
	}
	if name, host, ok := bus.SplitSeatAddress(ev.From); ok {
		if email := lookup(host); email != "" {
			return email
		}
		return lookup(name)
	}
	return lookup(ev.From)
}
