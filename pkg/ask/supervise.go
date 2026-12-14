package ask

import "strings"

// SupervisionPolicy snapshots the latest owner request for each item once
// per tick. Reading the backlog must never itself raise a need.
func SupervisionPolicy() (func(item string) (bool, error), error) {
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
	return func(item string) (bool, error) {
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
		if granted, ok := grants[kind]; ok {
			return granted, nil
		}
		v, err := policyVerdict(Request{Kind: KindApproval, Approval: &Approval{Source: SourceNeeds, Need: &Need{Human: owner, Kind: NeedApproval, Key: key, Labels: []string{"supervise", kind}}}})
		if err == nil {
			grants[kind] = v.allowed
		}
		return v.allowed, err
	}, nil
}
