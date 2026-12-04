package meet

import (
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
)

// seatTarget is an addressee after the common send-time validation.
type seatTarget struct {
	// Seat is what a room stores: an agent name, an instance UUID, or a role
	// label (the seat, never its current holder).
	Seat string
	// Party snapshots an instance addressee; nil otherwise.
	Party *bus.Party
	// Role is true when Seat is a role address.
	Role bool
	// Warning is a caveat known at resolve time, e.g. a vacant seat.
	Warning string
}

// resolveSeatTarget adapts the common recipient identity to a room seat.
// A roster can vouch for a legacy seat that predates the fleet catalog.
func resolveSeatTarget(typed string, st *State) (seatTarget, error) {
	rec, err := bus.ResolveRecipient(typed, func(name string) (string, bool) {
		addr := canonAgent(name)
		if st != nil && participantSeat(st, addr) {
			return addr, true
		}
		_, ok := registeredAgentFn(name)
		return addr, ok
	})
	if err != nil {
		return seatTarget{}, fmt.Errorf("meet: %w", err)
	}
	switch rec.Kind {
	case bus.TargetInstance:
		return seatTarget{Seat: strings.ToLower(rec.Party.UUID), Party: rec.Party}, nil
	case bus.TargetRole:
		return seatTarget{Seat: rec.Label, Role: true, Warning: rec.Warning}, nil
	case bus.TargetContact:
		return seatTarget{}, fmt.Errorf("meet: %w", bus.ContactRouteError(rec))
	}
	return seatTarget{Seat: rec.Addr}, nil
}

func roomRecipientNotSeated(st *State, seat string) error {
	return fmt.Errorf("meet: failed: [%s] %s has no seat in room %s; invite it with `bashy meet invite %s %s`",
		bus.ReasonNotInCircle, seatLabel(seat), st.ID, st.ID, seat)
}

// instanceSeat reports whether name is an ACTIVE instance UUID; a retired one
// is an error carrying the bus's actionable retired-recipient text.
func instanceSeat(name string) (bool, error) {
	id, ok := bus.ExplicitInstanceID(name)
	if !ok {
		return false, nil
	}
	rec, err := bus.ResolveRecipient(id)
	if err != nil {
		return false, fmt.Errorf("meet: %w", err)
	}
	return rec.Kind == bus.TargetInstance, nil
}
