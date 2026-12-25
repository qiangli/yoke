package ask

import (
	"errors"
	"fmt"
	"time"
)

// Reports are the needs requests that need no decision: a triage routing
// request, which is how a filed todo is put on the chain's way, and the info
// notice the automatic error intake raises. A report has no options and
// declares no fields such as a cost: a request that has them asks for a
// choice, whatever its kind says. The only
// answer a person gives it is that they have seen it, so the sprint board sets
// reports apart from the requests that wait on a choice, and clears them
// together.

// Info is also how an agent asks the person something (the Meet director
// answers such a request with text), so kind alone does not make a report:
// the intake's notice carries its tier, as findPrecedent reads it too.

// clearedReason tells the requester what a clear-all means: its verdict is the
// same allow an approval carries, and it is not one.
const clearedReason = "seen, not an approval: cleared with the other reports"

// IsReport reports whether r is a report that needs no decision: a triage
// routing request, or an info notice the automatic intake raised.
func (r Request) IsReport() bool {
	if !r.IsNeed() {
		return false
	}
	n := r.Approval.Need
	if len(r.Approval.Options) > 0 || len(n.Fields) > 0 {
		return false
	}
	switch n.Kind {
	case NeedTriage:
		return true
	case NeedInfo:
		return n.Tier != ""
	}
	return false
}

// ClearableReport reports whether clearing reports may answer r: a report
// that carries no risk tag. A clear-all never answers an approval, a decision
// or a tagged request.
func (r Request) ClearableReport() bool {
	return r.IsReport() && len(r.Approval.Need.Risk) == 0
}

// reportNeedsNoDecision mirrors ClearableReport at raise time, before the
// approval exists: a triage routing request or an info notice (its tier set)
// with no options, no declared fields and no risk tag has nothing for a person
// to decide. Such a report is raised silently — no notification to anyone, not
// counted or listed for a person, self-reaping after ReportTTL (todo
// 8b2f9be8755f). If any of those are present, or the kind asks a question, it
// is not a report and reaches the chain as before.
func reportNeedsNoDecision(n *Need, options []ApprovalOption) bool {
	if n == nil || len(options) > 0 || len(n.Fields) > 0 || len(n.Risk) > 0 {
		return false
	}
	switch n.Kind {
	case NeedTriage:
		return true
	case NeedInfo:
		return n.Tier != ""
	}
	return false
}

// ClearReports records that the human has seen every report waiting on them
// that may be cleared (ClearableReport). It answers nothing else, whatever is
// asked of it: not an approval, a decision or a tagged request. A report
// answered elsewhere meanwhile is not counted. The error names each report
// that could not be answered; the count is what was cleared.
func ClearReports(now time.Time, caller Caller) (int, error) {
	pending, err := PendingNeeds()
	if err != nil {
		return 0, err
	}
	cleared := 0
	var failures []error
	for _, r := range pending {
		if !NeedsHuman(r, now) || !r.ClearableReport() {
			continue
		}
		if _, err := Decide(r.ID, Decision{Verdict: VerdictAllow, Reason: clearedReason}, DecideOpts{Via: ViaBoard, Caller: caller}); err != nil {
			if errors.Is(err, ErrDecided) {
				continue
			}
			failures = append(failures, fmt.Errorf("%s: %w", shortID(r.ID), err))
			continue
		}
		cleared++
	}
	return cleared, errors.Join(failures...)
}
