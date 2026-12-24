package ask

import (
	"errors"
	"fmt"
	"strings"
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

// redactedMark is what pkg/feedback writes in place of a word it does not
// keep. The mark is copied rather than imported so pkg/ask does not inherit
// the feedback intake's dependency graph for one word.
const redactedMark = "<redacted>"

// clearedReason tells the requester what a clear-all means: its verdict is the
// same allow an approval carries, and it is not one.
const clearedReason = "seen, not an approval: cleared with the other reports"

// ErrUnreadableReport refuses to put a fully redacted report to a person.
var ErrUnreadableReport = errors.New("approve: the report's text is fully redacted, so it is not put to a person; the record stays in the host intake")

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

// FullyRedactedReport reports whether r is a report whose text says nothing
// a person could act on. A captured failure is titled "command path: cause",
// and the redaction that protects the host keeps of the cause only a few
// common words. When, after the command path, more words are redaction marks
// than are not, the report cannot be read: it stays in the host intake and is
// not put to a person. A report that says what happened keeps its words.
func (r Request) FullyRedactedReport() bool {
	if !r.ClearableReport() {
		return false
	}
	cause := r.Approval.Need.Title
	if i := strings.Index(cause, ": "); i >= 0 {
		cause = cause[i+2:]
	}
	words := strings.Fields(cause)
	marks := 0
	for _, w := range words {
		if w == redactedMark {
			marks++
		}
	}
	return marks > 0 && marks*2 > len(words)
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
