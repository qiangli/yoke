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
		v, err := policyVerdict(Request{Kind: KindApproval, Approval: &Approval{Source: SourceNeeds, Need: &Need{Human: owner, Kind: NeedApproval, Key: key, Labels: []string{"supervise", kind}}}})
		return v.allowed, err
	}, nil
}
