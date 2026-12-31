package bus

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

// Resolve the whole handoff chain against one board snapshot before
// appending anything. A conductor address names one sprint; a manager
// name can be reused and must keep receiving mail while active.
func sprintForward(target string) (string, string, error) {
	if role.SprintSeats == nil {
		return target, "", nil
	}
	seats, err := role.SprintSeats(time.Now())
	if err != nil {
		return "", "", fmt.Errorf("mb send: cannot check sprint seats: %w; check bashy sprint list", err)
	}
	next := target
	seen := map[int64]bool{}
	notice := ""
	for {
		name := strings.TrimPrefix(next, "@")
		if name == "" || strings.EqualFold(name, "steward") {
			return next, notice, nil
		}
		var matches []role.SprintSeat
		roleID, _ := strconv.ParseInt(strings.TrimPrefix(strings.ToLower(name), "conductor:"), 10, 64)
		byRole := strings.HasPrefix(strings.ToLower(name), "conductor:")
		for _, s := range seats {
			if byRole {
				if s.Number == roleID && s.Ended {
					matches = append(matches, s)
					break
				}
				continue
			}
			if !s.Ended && strings.EqualFold(name, s.Holder) {
				return next, notice, nil
			}
			if !strings.EqualFold(name, s.Owner) {
				continue
			}
			if !s.Ended {
				return next, notice, nil
			}
			matches = append(matches, s)
		}
		if len(matches) == 0 {
			return next, notice, nil
		}
		if !byRole {
			instances, err := InstanceStoreFn().List()
			if err != nil {
				return "", "", storeError(err)
			}
			for _, i := range instances {
				if i.Active() && (strings.EqualFold(name, i.Label) || strings.EqualFold(name, i.Handle)) {
					return next, notice, nil
				}
			}
			// A member at work reads its own mail, whatever sprints it once led.
			// A session that only sits in a meeting gets none.
			cards, err := room.PeekMembers()
			if err != nil {
				return "", "", fmt.Errorf("mb send: cannot look for a live %s: %w; check bashy chat sessions", name, err)
			}
			for _, c := range cards {
				if room.HasCapability(c, room.CapInboxDelivery) && (strings.EqualFold(name, c.Nick) || strings.EqualFold(name, c.ID)) {
					return next, notice, nil
				}
			}
		}
		retired := matches[0]
		for _, other := range matches[1:] {
			if retired.Successor == "" || !strings.EqualFold(retired.Successor, other.Successor) {
				options := make([]string, len(matches))
				for i, seat := range matches {
					options[i] = fmt.Sprintf("bashy mb send conductor:%d", seat.Number)
				}
				return "", "", fmt.Errorf("mb send: retired seats for %s have no common successor; use %s or bashy ask", name, strings.Join(options, ", "))
			}
		}
		if retired.Successor == "" || seen[retired.Number] {
			return "", "", fmt.Errorf("mb send: seat %s retired with sprint #%d without a usable successor; use bashy mb send steward or bashy ask", name, retired.Number)
		}
		seen[retired.Number] = true
		next = retired.Successor
		if notice != "" {
			notice += "\n"
		}
		notice += fmt.Sprintf("forwarded to %s: seat %s retired with sprint #%d", next, name, retired.Number)
	}
}
