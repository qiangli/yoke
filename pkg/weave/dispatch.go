package weave

import (
	"context"
	"github.com/qiangli/yoke/pkg/artifact"
	"github.com/qiangli/yoke/pkg/cligw"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/ladder"
	"time"
)

// DispatchLimits reuses the launch pressure check without making a reservation.
func DispatchLimits(ctx context.Context) dispatch.Limits {
	p, _ := cligw.LoadPolicy()
	l := dispatch.Limits{VendorMax: p.VendorConcurrencyCaps}
	if ctx == nil {
		ctx = context.Background()
	}
	if check := weaveResourceHooks(ctx).CheckHost; check != nil {
		if err := check(ctx, WeaveResourceDemand{}); err != nil {
			l.HostBlocked = err.Error()
		}
	} else if st, ok, _ := artifact.LoadPressureState(""); ok && st.Activated && st.GrowthBlocked {
		l.HostBlocked = "host pressure"
	}
	for _, dir := range weaveAllQueueDirs() {
		q, err := loadWeaveQueue(dir)
		if err != nil {
			continue
		}
		for _, r := range q.Items {
			if r != nil && (r.State == "working" || r.State == "allocated") {
				l.Count(q.Root, r.Tool)
			}
		}
	}
	return l
}

// DispatchStandings attaches the ladder tie-break and cached seat exclusions.
func DispatchStandings(at time.Time, agents []dispatch.Agent) {
	events, _ := sprintAssignReadEvents()
	rep := ladder.Replay(events, ladder.SeasonOf(at))
	dirs := weaveAllQueueDirs()
	for i := range agents {
		a := &agents[i]
		if rec := rep.Agents[a.Tool+":"+a.Model]; rec != nil {
			a.Rating = rec.Standings[ladder.DutyCode].R
		}
		if blocked, why := SeatQuotaStatus(dirs, a.Tool, a.Model, a.Name, at); blocked {
			a.Blocked = why
		}
	}
}
