package ask

import "strings"

// SupervisionLimits bound unattended fixes under one root request.
type SupervisionLimits struct {
	Priority    string `yaml:"priority" json:"priority"`
	MaxDepth    int    `yaml:"max_depth" json:"max_depth"`
	RootSprints int    `yaml:"root_sprints" json:"root_sprints"`
	Failures    int    `yaml:"failures" json:"failures"`
}

func DefaultSupervisionLimits() SupervisionLimits {
	return SupervisionLimits{Priority: "p1", MaxDepth: 2, RootSprints: 3, Failures: 3}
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
