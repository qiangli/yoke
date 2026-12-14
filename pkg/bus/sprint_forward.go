package bus

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/role"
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
		var retired role.SprintSeat
		roleID, _ := strconv.ParseInt(strings.TrimPrefix(strings.ToLower(name), "conductor:"), 10, 64)
		byRole := strings.HasPrefix(strings.ToLower(name), "conductor:")
		for _, s := range seats {
			if byRole {
				if s.Number == roleID && s.Ended {
					retired = s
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
			// A shared manager name is not a particular retired seat.
			// Only conductor:N can select one of several past sprints.
			if !s.Ended || retired.Number != 0 {
				return next, notice, nil
			}
			retired = s
		}
		if retired.Number == 0 {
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
