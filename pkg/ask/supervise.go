package ask

import (
	"os"
	"slices"
	"strings"
	"time"
)

// SupervisionLimits bound unattended fixes under one root request.
type SupervisionLimits struct {
	Kinds          []string      `yaml:"kinds" json:"kinds"`
	SupervisorBand int           `yaml:"supervisor_band" json:"supervisor_band"`
	StallFresh     time.Duration `yaml:"stall_fresh" json:"stall_fresh"`
	StallClaimed   time.Duration `yaml:"stall_claimed" json:"stall_claimed"`
	Priority       string        `yaml:"priority" json:"priority"`
	MaxDepth       int           `yaml:"max_depth" json:"max_depth"`
	RootSprints    int           `yaml:"root_sprints" json:"root_sprints"`
	Failures       int           `yaml:"failures" json:"failures"`
	// WaterMarkDays sizes the water mark: open stories in sprints above this
	// many days of closed-per-day hold new starts (S914 W3).
	WaterMarkDays float64 `yaml:"water_mark_days,omitempty" json:"water_mark_days,omitempty"`
	// MarksWindow is the window the mark and the growth trigger are read over.
	MarksWindow time.Duration `yaml:"marks_window,omitempty" json:"marks_window,omitempty"`
}

func DefaultSupervisionLimits() SupervisionLimits {
	return SupervisionLimits{Kinds: []string{"bug"}, SupervisorBand: 5, Priority: "p1", MaxDepth: 2, RootSprints: 3, Failures: 3, StallFresh: 10 * time.Minute, StallClaimed: 30 * time.Minute,
		WaterMarkDays: 10, MarksWindow: 7 * 24 * time.Hour}
}

// AllowsKind is shared by steward findings and direct source reports.
func (l SupervisionLimits) AllowsKind(kind string) bool {
	return kind != "" && slices.Contains(l.Kinds, kind)
}

// WaterMarkSettings resolves the water mark and its window; a rules file
// that predates them keeps the shipped defaults.
func WaterMarkSettings() (days float64, window time.Duration) {
	def := DefaultSupervisionLimits()
	days, window = def.WaterMarkDays, def.MarksWindow
	if rf, _, err := LoadRules(""); err == nil && rf != nil {
		if rf.Supervise.WaterMarkDays > 0 {
			days = rf.Supervise.WaterMarkDays
		}
		if rf.Supervise.MarksWindow > 0 {
			window = rf.Supervise.MarksWindow
		}
	}
	return days, window
}

// StallThresholds resolves worker, manager and steward inactivity windows.
func StallThresholds(flagFresh, flagClaimed time.Duration) (fresh, claimed time.Duration) {
	limits := DefaultSupervisionLimits()
	if rf, _, err := LoadRules(""); err == nil && rf != nil {
		limits = rf.Supervise
	}
	resolve := func(flag time.Duration, env string, setting time.Duration) time.Duration {
		if flag > 0 {
			return flag
		}
		if d, err := time.ParseDuration(os.Getenv(env)); err == nil && d > 0 {
			return d
		}
		return setting
	}
	return resolve(flagFresh, "BASHY_STALL_FRESH", limits.StallFresh), resolve(flagClaimed, "BASHY_STALL_CLAIMED", limits.StallClaimed)
}

// SupervisionPolicy snapshots the latest owner request for each item once
// per tick. Reading the backlog must never itself raise a need.
func SupervisionPolicy() (func(item string) (bool, error), error) {
	check, err := SupervisionGate()
	if err != nil {
		return nil, err
	}
	return func(item string) (bool, error) { return check(item, false) }, nil
}

// SupervisionGate gives an eligible fix a default grant only when the
// owner has neither decided the item nor supplied a matching host rule.
func SupervisionGate() (func(item string, eligibleFix bool) (bool, error), error) {
	rows, err := ListApprovals()
	if err != nil {
		return nil, err
	}
	owner := needHuman()
	latest := map[string]Request{}
	for _, r := range rows {
		if !r.IsNeed() {
			continue
		}
		n := r.Approval.Need
		if n.Kind != NeedApproval || !strings.HasPrefix(n.Key, "supervise:") || n.Human != owner {
			continue
		}
		if old, ok := latest[n.Key]; !ok || r.Created.After(old.Created) {
			latest[n.Key] = r
		}
	}
	// Rule matching depends only on the fixed kind and labels. Evaluate once
	// for each kind, even on a board containing thousands of open todos.
	grants := map[string]bool{}
	return func(item string, eligibleFix bool) (bool, error) {
		if owner == "" || owner == "unknown" {
			return false, nil
		}
		key := "supervise:" + item
		if r, ok := latest[key]; ok {
			d, ok := LoadDecision(r.ID)
			return ok && r.Approval.Need.Title == "Supervise "+item+"?" && d.Allowed() && d.By == owner && d.OnBehalfOf == "" && (d.Via == ViaHuman || d.Via == ViaBoard || d.Via == ViaRemote || d.Via == ViaChat), nil
		}
		kind, _, _ := strings.Cut(item, ":")
		if kind != "todo" && kind != "sprint" {
			return false, nil
		}
		cacheKey := kind
		labels := []string{"supervise", kind}
		if eligibleFix && kind == "todo" {
			cacheKey = "fix"
			labels = append(labels, "fix")
		}
		if granted, ok := grants[cacheKey]; ok {
			return granted, nil
		}
		v, err := policyWithFallback(Request{Kind: KindApproval, Approval: &Approval{Source: SourceNeeds, Need: &Need{Human: owner, Kind: NeedApproval, Key: key, Labels: labels}}}, cacheKey == "fix")
		if err == nil {
			grants[cacheKey] = v.allowed
		}
		return v.allowed, err
	}, nil
}
