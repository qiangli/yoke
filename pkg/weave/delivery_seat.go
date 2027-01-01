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
	target = strings.TrimSpace(strings.TrimPrefix(target, "@"))
	target = strings.TrimPrefix(strings.TrimPrefix(target, "member:"), "role:")
	if target == "" {
		return "", ""
	}
	var roles []bus.HostRole
	if bus.HostRoles != nil {
		roles = bus.HostRoles()
	}
	for _, label := range []string{"assistant", "steward"} {
		var holder, instance, topic string
		for _, r := range roles {
			if r.Label == label {
				holder, instance, topic = r.Holder, r.HolderInstance, r.Topic
				break
			}
		}
		if holder == "" && label == "steward" {
			holder = team.RunningSteward()
		}
		if strings.EqualFold(target, label) || strings.EqualFold(target, topic) {
			return label, holder
		}
		if holder == "" || strings.EqualFold(target, "steward") {
			continue
		}
		if deliveryIdentity(target, holder, instance) {
			return label, holder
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
