package ask

import (
	"context"
	"time"

	"github.com/qiangli/yoke/pkg/team"
)

func init() {
	team.PendingActivity = pendingActivity
	team.ConfirmAssistant = func(ctx context.Context, key, title string, shown func(string)) (string, error) {
		return OwnerYes(ctx, key, title, func(r Request) { shown(r.ID) })
	}
}

// Use only stored routing facts. Resolving the reporting graph here could
// maintain seats during an otherwise read-only remote board request.
func pendingActivity(now time.Time) map[string]string {
	out := map[string]string{}
	pending, _ := InspectPending()
	for _, r := range pending {
		key := r.Requester.Principal
		state := "waiting_owner"
		if a := r.Approval; a != nil {
			if a.Session != "" {
				key = a.Session
			}
			if n := a.Need; n != nil {
				if r.ClearableReport() {
					continue
				}
				key = n.From
				if (n.RequestRoute != nil && n.CurrentLink != "" && n.CurrentLink != "owner" && !n.stewardDeadlinePassed(now)) || (n.RequestRoute == nil && n.Route == RouteDelegate && n.Delegate != "" && (n.Deadline.IsZero() || now.Before(n.Deadline))) {
					state = "waiting_member"
				}
			}
		}
		if key != "" && out[key] != "waiting_owner" {
			out[key] = state
		}
	}
	return out
}
