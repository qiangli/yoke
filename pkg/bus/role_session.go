package bus

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

// CheckRoleSession rules out a known one-shot recipient. Absence from the
// room is not a refusal: a host may be about to launch a managed session.
// An empty target checks only the caller. A steward launch claims the role
// before opening its own chat, even if the member has a separate task.
func CheckRoleSession(target string) error {
	cards, err := room.PeekMembers()
	if err != nil {
		return fmt.Errorf("check role sessions: %w", err)
	}
	return checkRoleSession(target, cards)
}

func checkRoleSession(target string, cards []room.Card) error {
	target = strings.TrimPrefix(strings.TrimSpace(target), "@")
	var task *room.Card
	for i, c := range cards {
		if c.Mode != "oneshot" {
			continue
		}
		if target != "" && target == c.ID {
			return oneShotRoleError(c)
		}
		if target == "" || fleet.SameMember(target, cmp.Or(c.Member, c.Nick)) {
			task = &cards[i]
		}
	}
	if task == nil {
		return nil
	}

	// A worker can share the member name of an interactive session. Only the
	// dispatched harness identifies that worker, never the shared launcher PID.
	caller := roleCaller(cards)
	if caller != nil && caller.Mode == "oneshot" && (target == "" || fleet.SameMember(target, cmp.Or(caller.Member, caller.Nick))) {
		return oneShotRoleError(*caller)
	}
	if target == "" {
		return nil
	}
	for _, c := range cards {
		if !takesRoleMessages(c) {
			continue
		}
		if c.ID == target || fleet.SameMember(target, cmp.Or(c.Member, c.Nick)) {
			return nil
		}
	}
	return oneShotRoleError(*task)
}

func roleCaller(cards []room.Card) *room.Card {
	var caller *room.Card
	NearestAncestor(func(pid int) bool {
		for i, c := range cards {
			if c.HarnessPID != pid {
				continue
			}
			if c.HarnessStart != "" {
				if start, ok := room.PIDStart(pid); !ok || start != c.HarnessStart {
					continue
				}
			}
			caller = &cards[i]
			return true
		}
		return false
	})
	return caller
}

func takesRoleMessages(c room.Card) bool {
	if c.Mode == "external" || c.LeaseUntil != "" {
		until, err := time.Parse(time.RFC3339, c.LeaseUntil)
		if err != nil || !time.Now().Before(until) {
			return false
		}
	}
	switch c.Mode {
	case "oneshot", "peek", "shell":
		return false
	case "interactive", "session", "foreman", "steward":
		return true
	}
	return c.CtlSock != "" || room.HasCapability(c, room.CapInboxDelivery) || room.HasCapability(c, room.CapInboxStream)
}

func oneShotRoleError(c room.Card) error {
	name := cmp.Or(c.Member, c.Nick, c.Binding)
	return fmt.Errorf("%s is running a one-shot task that cannot take messages. Open a conversation first: bashy chat -i --agent %s", name, shellQuoteRef(name))
}
