package weave

import (
	"context"
	"fmt"
	"time"

	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/ladder"
	"github.com/qiangli/yoke/pkg/llmbudget"
)

var sprintAssignmentQuota = dispatch.Snapshot

// scoredWorkers projects the eligible seats onto the same decision as
// resources utilization. Runner-up uses the same reading minus the winner.
func scoredWorkers(ctx context.Context, task ladder.StoryTask, repo string, pool []ladder.Entrant, premium bool) (ladder.Pick, ladder.Pick, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	limits := DispatchLimits(ctx)
	limits.AllowPremium = premium
	accounts := sprintAssignmentQuota(ctx, now)
	cat := fleetCatalog()
	var agents []dispatch.Agent
	var cause string
	for _, e := range pool {
		if role, _ := deliverySeat(e.Agent); role != "" {
			continue
		}
		if !e.Free || e.Band < task.Band {
			continue
		}
		_, _, model, _ := cat.Binding(e.Agent)
		q := accounts.For(llmbudget.QuotaAccount(model))
		if q.Lane == llmbudget.LaneAPIKey && !premium {
			cause = "metered account requires --allow-premium"
		}
		if q.Headroom != nil && *q.Headroom < dispatch.QuotaFloor() {
			cause = "quota below floor"
		}
		if cap, ok := limits.VendorMax[e.Vendor]; ok && limits.VendorBusy[e.Vendor] >= cap {
			cause = "vendor cap reached for " + e.Vendor
		}
		agents = append(agents, dispatch.Agent{Name: e.Agent, Tool: e.Vendor, Model: model.Name, Band: e.Band, Rating: e.Standings[task.Duty].R, Quota: q})
	}
	item := dispatch.Item{Kind: "todo", ID: task.ID, Band: task.Band, Repo: repo}
	next := func() ladder.Pick {
		matches := dispatch.Match(now, []dispatch.Item{item}, agents, limits)
		if len(matches) == 0 {
			return ladder.Pick{Reason: "wait"}
		}
		p := matches[0]
		for i, a := range agents {
			if a.Name == p.Agent.Name {
				agents = append(agents[:i], agents[i+1:]...)
				break
			}
		}
		s := p.Score
		pick := ladder.Pick{Agent: p.Agent.Name, Reason: fmt.Sprintf("match lane=%d (%s) surplus/h=%.3f (%s) weekly-ahead=%.2f (%s) band=L%d rating=%.1f (%s)", s.Lane, s.Sources["lane"], s.Surplus, s.Sources["surplus"], s.Pace, s.Sources["pace"], s.Band, s.Rating, s.Sources["rating"])}
		for _, e := range pool {
			if e.Agent == pick.Agent {
				if standing, ok := e.Standings[task.Duty]; ok {
					pick.Expected = ladder.Expected(ladder.Rating{R: standing.R, RD: standing.RD}, ladder.Rating{R: task.Rating, RD: 50})
				}
				break
			}
		}
		return pick
	}
	winner := next()
	if winner.Agent != "" {
		return winner, next(), nil
	}
	if limits.RepoBusy[dispatch.RepoKey(repo)] >= 3 {
		cause = "repository run cap reached"
	}
	if limits.HostBlocked != "" {
		cause = limits.HostBlocked
	}
	if cause == "" {
		cause = "no free eligible seat"
	}
	return winner, ladder.Pick{}, fmt.Errorf("capacity wait: no agent available for L%d or higher (%s); run bashy resources utilization --json", task.Band, cause)
}

// Repairs are queued at triage. Select at launch, when quota, pressure,
// cooldowns and the set of busy workers reflect the current host.
func repairPick(ctx context.Context, root string, it *weaveItem) (ladder.Pick, error) {
	exclusions, err := sprintAssignExcludeOptions(nil, nil)
	if err != nil {
		return ladder.Pick{}, err
	}
	events, err := sprintAssignReadEvents()
	if err != nil {
		return ladder.Pick{}, err
	}
	pool, _, err := sprintAssignPool(root, events, time.Now(), exclusions)
	if err != nil {
		return ladder.Pick{}, err
	}
	task := ladder.StoryTask{ID: it.Register, Duty: ladder.DutyCode, Band: it.Band}
	pick, _, err := scoredWorkers(ctx, task, root, pool, false)
	return pick, err
}
