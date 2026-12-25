package dispatch

import (
	"cmp"
	"fmt"
	"github.com/qiangli/yoke/pkg/llmbudget"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Item struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Label    string `json:"label,omitempty"`
	Band     int    `json:"band,omitempty"`
	Priority string `json:"priority,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Sprint   int64  `json:"sprint,omitempty"`
}
type Agent struct {
	Name string `json:"name"`
	// MemberID is the catalog's stable id; it survives a rename or a change
	// of model. Nick is what people call the member.
	MemberID string  `json:"member_id,omitempty"`
	Nick     string  `json:"nick,omitempty"`
	Tool     string  `json:"tool,omitempty"`
	Model    string  `json:"model,omitempty"`
	Provider string  `json:"provider,omitempty"`
	Band     int     `json:"band,omitempty"`
	Quota    Reading `json:"quota"`
	Rating   float64 `json:"rating,omitempty"`
	Blocked  string  `json:"blocked,omitempty"`
}
type Assignment struct {
	Item    Item   `json:"item"`
	Agent   Agent  `json:"agent"`
	Score   Score  `json:"score"`
	Command string `json:"command"`
}
type Limits struct {
	RepoBusy, VendorBusy, VendorMax map[string]int
	RepoMax                         int
	HostBlocked                     string
	AllowPremium                    bool
}
type Score struct {
	Lane    int               `json:"lane"`
	Surplus float64           `json:"surplus_per_hour"`
	Pace    float64           `json:"weekly_ahead"`
	Band    int               `json:"band"`
	Rating  float64           `json:"rating"`
	Sources map[string]string `json:"sources"`
}

func QuotaFloor() float64 {
	if f, e := strconv.ParseFloat(os.Getenv("BASHY_QUOTA_FLOOR"), 64); e == nil && f >= 0 && f <= 1 {
		return f
	}
	return .05
}
func score(at time.Time, a Agent) Score {
	q := a.Quota
	s := Score{Band: a.Band, Rating: a.Rating, Sources: map[string]string{"band": "fleet", "rating": "no history", "pace": "unmeasured", "surplus": "no history", "lane": "unmeasured"}}
	if a.Rating != 0 {
		s.Sources["rating"] = "ladder"
	}
	switch q.Lane {
	case llmbudget.LaneSubscription:
		s.Lane = 3
	case llmbudget.LaneLocal:
		s.Lane = 2
	case llmbudget.LaneAPIKey:
		s.Lane = -1
	}
	if q.Lane != "" {
		s.Sources["lane"] = "llmbudget " + q.Account
	}
	if q.Surplus != nil && q.ResetAt != nil && q.ResetAt.After(at) {
		s.Surplus = *q.Surplus / max(1.0/60, q.ResetAt.Sub(at).Hours())
		s.Sources["surplus"] = "forecast-history / hours to reset"
	}
	if q.WeeklyAhead != nil {
		s.Pace = *q.WeeklyAhead
		s.Sources["pace"] = "weekly quota vs elapsed fraction"
	}
	return s
}
func (s Score) better(b Score) bool {
	return cmp.Or(cmp.Compare(s.Lane, b.Lane), cmp.Compare(s.Surplus, b.Surplus), cmp.Compare(b.Pace, s.Pace), cmp.Compare(b.Band, s.Band), cmp.Compare(s.Rating, b.Rating)) > 0
}
func priority(p string) string {
	if p == "" {
		return "z"
	}
	return strings.ToLower(p)
}
func RepoKey(repo string) string {
	if repo == "" {
		return ""
	}
	return filepath.Base(repo)
}
func (l *Limits) Count(repo, vendor string) {
	if l.RepoBusy == nil {
		l.RepoBusy = map[string]int{}
	}
	if l.VendorBusy == nil {
		l.VendorBusy = map[string]int{}
	}
	if repo != "" {
		l.RepoBusy[RepoKey(repo)]++
	}
	if vendor != "" {
		l.VendorBusy[vendor]++
	}
}

// Match reserves only within this projection. No admission policy is mutated.
func Match(at time.Time, items []Item, agents []Agent, l Limits) []Assignment {
	if l.HostBlocked != "" {
		return nil
	}
	if l.RepoMax <= 0 {
		l.RepoMax = 3
	}
	l.RepoBusy = maps.Clone(l.RepoBusy)
	l.VendorBusy = maps.Clone(l.VendorBusy)
	work := append([]Item(nil), items...)
	sort.SliceStable(work, func(i, j int) bool {
		x, y := work[i], work[j]
		return cmp.Or(cmp.Compare(priority(x.Priority), priority(y.Priority)), cmp.Compare(y.Band, x.Band), cmp.Compare(x.ID, y.ID)) < 0
	})
	floor := QuotaFloor()
	var pool []Assignment
	for _, a := range agents {
		if a.Blocked != "" || a.Quota.Headroom != nil && *a.Quota.Headroom < floor || a.Quota.Lane == llmbudget.LaneAPIKey && !l.AllowPremium {
			continue
		}
		pool = append(pool, Assignment{Agent: a, Score: score(at, a)})
	}
	sort.SliceStable(pool, func(i, j int) bool {
		x, y := pool[i], pool[j]
		if x.Score.better(y.Score) {
			return true
		}
		return !y.Score.better(x.Score) && x.Agent.Name < y.Agent.Name
	})
	var out []Assignment
	for _, item := range work {
		if l.RepoBusy[RepoKey(item.Repo)] >= l.RepoMax {
			continue
		}
		for i, p := range pool {
			a := p.Agent
			if a.Band < item.Band {
				continue
			}
			if cap, ok := l.VendorMax[a.Tool]; ok && l.VendorBusy[a.Tool] >= cap {
				continue
			}
			p.Item = item
			p.Command = command(item, a)
			out = append(out, p)
			l.Count(item.Repo, a.Tool)
			pool = append(pool[:i], pool[i+1:]...)
			break
		}
	}
	return out
}

var plain = regexp.MustCompile("^[a-zA-Z0-9_./:@+-]+$")

func quote(s string) string {
	if plain.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
func command(i Item, a Agent) string {
	if i.Sprint > 0 && (i.Kind == "todo" || i.Kind == "") {
		repo := i.Repo
		if repo == "" {
			repo = "."
		}
		return fmt.Sprintf("bashy sprint assign %d %s --agent %s --repo %s", i.Sprint, quote(i.ID), quote(a.Name), quote(repo))
	}
	return "bashy delegate --agent " + quote(a.Name) + " " + quote("Handle "+i.Kind+" "+i.ID+" in "+i.Repo)
}
