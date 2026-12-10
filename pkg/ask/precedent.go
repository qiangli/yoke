package ask

import (
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/decision"
	"github.com/qiangli/yoke/pkg/kb"
)

const (
	ViaPrecedent       = "precedent"
	viaQuestionRefused = "question-refused"
	viaForgotten       = "forgotten"
)

func findPrecedent(r Request) (Decision, error) {
	// Runtime triage is an incident notice. An acknowledgment of a
	// previous incident cannot acknowledge a new notification.
	n := r.Approval.Need
	if n.Kind == NeedInfo && n.Tier != "" {
		return Decision{}, nil
	}
	question, options := approvalQuestion(r)
	key := decision.KeyOf(question, options)
	history, err := decision.History(key)
	if err != nil {
		return Decision{}, err
	}
	var row decision.Record
	for _, entry := range history {
		if entry.Kind != ruleTransition {
			row = entry
		}
		// A demotion follows the contrary answer in the journal. Keep the
		// owner's handoff open even if older answers still match the key.
		if entry.Via == ruleDemoted {
			return Decision{}, nil
		}
	}
	if row.Via == viaForgotten && reusableApproval(r, row) {
		return Decision{}, nil
	}

	// ask-route's rule pages use the same hash with its fixed routing
	// options. Accept either key, but only replay a recognizable choice.
	routeKey := decision.KeyOf(question, []decision.Option{
		{ID: "rule"}, {ID: "kb"}, {ID: "model"},
		{ID: "agent"}, {ID: "manager"}, {ID: "person"},
	})
	p, err := kb.FindRule(r.Requester.Cwd, key, routeKey)
	if err != nil {
		return Decision{}, err
	}
	if p != nil && (p.RuleContext == "" || p.RuleContext == approvalRuleContext(r.Approval.Source, n.Human, n.Kind, n.App)) {
		if d, ok := precedentChoice(r, ruleChoice(p)); ok {
			if p.RuleVerdict == VerdictAllow || p.RuleVerdict == VerdictDeny {
				d.Verdict = p.RuleVerdict
			}
			d.Precedent = firstNonEmpty(p.ID, p.Slug)
			return d, nil
		}
	}
	if reusableApproval(r, row) {
		if d, ok := precedentChoice(r, row.Choice); ok && row.ID != "" {
			// The verdict can differ from the option id (e.g. a named
			// option selected via approve allow --option).
			if verdict, _ := row.Replay["verdict"].(string); verdict == VerdictAllow || verdict == VerdictDeny {
				d.Verdict = verdict
			}
			d.Precedent = row.ID
			return d, nil
		}
	}
	return Decision{}, nil
}

// Typed approval records carry the original owner, kind and app in replay
// metadata. A shared journal cannot substitute another owner's app decision.
func reusableApproval(r Request, row decision.Record) bool {
	if row.Kind != decision.Approval || row.Via == ViaTimeout || row.Via == viaQuestionRefused {
		return false
	}
	if source, _ := row.Replay["source"].(string); source != "" && source != SourceNeeds {
		return false
	}
	if original, ok := row.Replay["need"].(map[string]any); ok {
		human, _ := original["human"].(string)
		kind, _ := original["kind"].(string)
		app, _ := original["app"].(string)
		n := r.Approval.Need
		return sameHuman(human, n.Human) && kind == n.Kind && app == n.App
	}
	return true
}

func precedentChoice(r Request, choice string) (Decision, bool) {
	d := Decision{By: ViaPrecedent, Via: ViaPrecedent}
	if hasOption(r.Approval.Options, choice) {
		d.OptionID = choice
		d.Verdict = VerdictAllow
		switch choice {
		case "no", VerdictDeny:
			d.Verdict = VerdictDeny
		}
	} else {
		switch choice {
		case "yes", VerdictAllow:
			d.Verdict = VerdictAllow
		case "no", VerdictDeny:
			d.Verdict = VerdictDeny
		default:
			return Decision{}, false
		}
	}
	if d.OptionID == "" {
		option := "yes"
		if d.Verdict == VerdictDeny {
			option = "no"
		}
		if hasOption(r.Approval.Options, option) {
			d.OptionID = option
		}
	}
	return d, true
}

// prepareOwner runs under the route lock before the owner handoff is saved.
func prepareOwner(r Request) (Decision, error) {
	n := r.Approval.Need
	d, err := findPrecedent(r)
	if err != nil {
		return Decision{}, err
	}
	if d.Precedent != "" {
		if canReplayPrecedent(r, d) {
			d.Reason = "Recorded precedent " + d.Precedent
			return d, nil
		}
		choice := firstNonEmpty(d.OptionID, d.Verdict)
		n.Precedent = d.Precedent
		n.Recommend = choice
	}
	return Decision{}, nil
}

func canReplayPrecedent(r Request, d Decision) bool {
	n := r.Approval.Need
	if nonDelegable(n.Risk) {
		return false
	}
	// App limits still govern an automatic allow when the current request
	// has different declared fields or the owner has changed the rules.
	if d.Allowed() && n.App != "" {
		verdict, _, err := checkDelegatedAllow(r)
		return err == nil && verdict.allowed
	}
	return true
}

func checkQuestion(r Request) error {
	n := r.Approval.Need
	if !n.CheckQuestion {
		return nil
	}
	const fix = "add options, recommendation and default to the original request, for example --option yes --option no --recommend yes --default no (run bashy approve request --help)"
	opts := r.Approval.Options
	if len(opts) < 2 || len(opts) > 3 {
		return fmt.Errorf("approve: a person-bound question needs two or three options — %s", fix)
	}
	seen := make(map[string]bool, len(opts))
	for _, o := range opts {
		if strings.TrimSpace(o.ID) == "" || seen[o.ID] {
			return fmt.Errorf("approve: a person-bound question needs distinct, non-empty options — %s", fix)
		}
		seen[o.ID] = true
	}
	if !seen[n.Recommend] || !seen[n.Default] {
		return fmt.Errorf("approve: recommendation and default must name offered options — %s", fix)
	}
	return nil
}
