package weave

import (
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

// deliverySeat checks the current occupants, including the launch and
// instance addresses that a role may use in place of a fleet name.
func deliverySeat(target string) (string, string) {
	target = strings.TrimPrefix(strings.TrimSpace(target), "@")
	explicitRole := strings.HasPrefix(target, "role:")
	target = strings.TrimPrefix(strings.TrimPrefix(target, "member:"), "role:")
	target = strings.TrimPrefix(target, "dhnt:agent/")
	if target == "" {
		return "", ""
	}
	seats := [...]bus.HostRole{{Label: "assistant"}, {Label: "steward"}}
	if bus.HostRoles != nil {
		for _, role := range bus.HostRoles() {
			for i := range seats {
				if role.Label == seats[i].Label {
					seats[i] = role
				}
			}
		}
	}
	if seats[1].Holder == "" {
		seats[1].Holder = team.RunningSteward()
	}
	// An explicit role address never names a worker. A bare alias can name
	// a registered member when no one holds the corresponding role.
	for _, seat := range seats {
		if strings.EqualFold(target, seat.Topic) {
			return seat.Label, seat.Holder
		}
		if strings.EqualFold(target, seat.Label) {
			if !explicitRole && seat.Holder == "" {
				if a, ok := fleetCatalog().Agent(target); ok {
					target = a.Name
					break
				}
			}
			return seat.Label, seat.Holder
		}
	}
	for _, seat := range seats {
		if seat.Holder != "" && deliveryIdentity(target, seat.Holder, seat.HolderInstance) {
			return seat.Label, seat.Holder
		}
	}
	return "", ""
}

func deliveryIdentity(target, holder, instance string) bool {
	if instance == "" {
		instance, _ = bus.ExplicitInstanceID(holder)
	}
	tid, _ := bus.ExplicitInstanceID(target)
	if tid != "" && instance != "" {
		return tid == instance
	}
	match := func(a, b string) bool {
		if a == "" || b == "" {
			return false
		}
		if fleet.SameMember(a, b) {
			return true
		}
		// A binding is an address only when explicitly supplied. Two
		// independently named workers can run the same model.
		if strings.Contains(a, ":") {
			if agent, ok := fleetCatalog().Agent(b); ok && strings.EqualFold(agent.MatrixKey(), a) {
				return true
			}
		}
		if strings.Contains(b, ":") {
			if agent, ok := fleetCatalog().Agent(a); ok && strings.EqualFold(agent.MatrixKey(), b) {
				return true
			}
		}
		return false
	}
	// Compare canonical members, never tool/model pairs inferred from
	// two names. Independent delegates may use the same provider and model.
	if !strings.ContainsAny(target, ":/") {
		if a, ok := fleetCatalog().Agent(target); ok {
			target = a.Name
		}
	}
	if match(target, holder) {
		return true
	}
	if instance != "" {
		if inst, err := bus.InstanceStoreFn().Get(instance); err == nil && (match(target, inst.Label) || match(target, inst.Family) || match(target, inst.Handle)) {
			return true
		}
	}
	cards, _ := room.PeekMembers()
	for _, c := range cards {
		if c.ID == "" {
			continue
		}
		names := bus.CardNames(c)
		var isHolder, isTarget bool
		for _, name := range names {
			isHolder = isHolder || strings.EqualFold(name, holder) || instance != "" && name == instance
			isTarget = isTarget || strings.EqualFold(name, target) || tid != "" && name == tid
		}
		// Expand aliases only for a card that actually contains one of
		// the two addresses. Never inherit a parent identity.
		if isHolder && (isTarget || match(c.Member, target)) || isTarget && match(c.Member, holder) {
			return true
		}
	}
	return false
}
