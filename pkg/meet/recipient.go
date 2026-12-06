package meet

import (
	"fmt"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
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
	if st != nil {
		name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(typed), "@"))
		if name != "" && !explicitRecipient(name) {
			matches := matchingRoomSeats(st, name)
			switch len(matches) {
			case 0:
				// Try the host's resolver below.
			case 1:
				if err := bus.CheckRecipientStore(); err != nil {
					return seatTarget{}, fmt.Errorf("meet: %w", err)
				}
				seat := matches[0]
				if _, instance := bus.ExplicitInstanceID(seat); !instance {
					return seatTarget{Seat: seat}, nil
				}
				// Validate and snapshot the selected instance by UUID.
				typed = seat
			default:
				return seatTarget{}, fmt.Errorf("meet: failed: [%s] %q matches multiple seats in room %s; use --to with an exact seat name or UUID from %s, or rename any nickname that also matches the exact name",
					bus.ReasonAmbiguous, name, st.ID, strings.Join(matches, ", "))
			}
		}
	}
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

// Explicit UUIDs and role addresses retain the bus's validation and semantics.
func explicitRecipient(name string) bool {
	if _, ok := bus.ExplicitInstanceID(name); ok {
		return true
	}
	if bus.HostRoles != nil {
		for _, role := range bus.HostRoles() {
			if strings.EqualFold(name, role.Label) || strings.EqualFold(name, role.Topic) {
				return true
			}
		}
	}
	return false
}

func matchingRoomSeats(st *State, name string) []string {
	canonical := canonAgent(name)
	agents, _ := fleet.New().Agents()
	nicknames := make(map[string]bool)
	for _, agent := range agents {
		if strings.EqualFold(name, agent.NickName()) {
			nicknames[strings.ToLower(agent.Name)] = true
		}
	}
	var matches []string
	for _, seat := range slices.Concat(st.Participants, st.Observers, []string{st.Human}) {
		if containsFold(matches, seat) {
			continue
		}
		if id, ok := bus.ExplicitInstanceID(seat); ok {
			inst, err := bus.InstanceStoreFn().Get(id)
			if err == nil && inst.Active() && !containsFold(matches, id) &&
				(strings.EqualFold(name, inst.Label) || strings.EqualFold(name, inst.Handle)) {
				matches = append(matches, id)
			}
			continue
		}
		if strings.EqualFold(name, seat) || strings.EqualFold(canonical, seat) || nicknames[strings.ToLower(seat)] {
			matches = append(matches, seat)
		}
	}
	return matches
}

func roomRecipientNotSeated(st *State, seat string) error {
	return fmt.Errorf("meet: failed: [%s] %s has no seat in room %s; invite it with `bashy meet invite %s %s`",
		bus.ReasonNotInCircle, seatLabel(seat), st.ID, st.ID, seat)
}

// instanceSeat reports whether name is an ACTIVE instance UUID or live
// instance label/handle; a retired or ambiguous one is an error carrying the
// bus's actionable text.
func instanceSeat(name string) (bool, error) {
	if id, ok := bus.ExplicitInstanceID(name); ok {
		rec, err := bus.ResolveRecipient(id)
		if err != nil {
			return false, fmt.Errorf("meet: %w", err)
		}
		return rec.Kind == bus.TargetInstance, nil
	}
	inst, found, err := bus.ResolveLiveInstanceByLabel(name)
	if err != nil {
		return false, fmt.Errorf("meet: %w", err)
	}
	return found && inst.Active(), nil
}
