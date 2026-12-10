package ask

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/decision"
	"github.com/qiangli/yoke/pkg/kb"
)

const (
	ruleTransition = "rule-transition"
	rulePromoted   = "rule-promoted"
	ruleDemoted    = "rule-demoted"
)

// answeredApproval excludes automatic outcomes from the evidence for learning.
func answeredApproval(row decision.Record) bool {
	return row.Kind == decision.Approval && row.Choice != "" &&
		(row.Decider.Kind == "person" || row.Decider.Kind == "agent") &&
		row.Via != ViaPrecedent && row.Via != ViaTimeout && row.Via != viaQuestionRefused && row.Via != viaForgotten
}

// learnApprovalRule reconciles a settled answer with the visible KB rule while
// the archive is still retryable. The journal is the evidence for transitions.
func learnApprovalRule(row decision.Record) error {
	if !answeredApproval(row) {
		return nil
	}
	key := decision.KeyOf(row.Question, row.Options)
	return kb.UpdateRule(row.Subject.Cwd, key, func(p *kb.Page, draft bool) (bool, error) {
		history, err := decision.History(key)
		if err != nil {
			return false, err
		}
		verdict, _ := row.Replay["verdict"].(string)
		context := recordRuleContext(row)
		if draft {
			p.RuleContext = context
			p.Title = row.Question
			p.RuleVerdict = verdict
			p.Body = fmt.Sprintf("%s: %s\n\n%s\n\nDecision: %s\n", row.Choice,
				strings.Join(strings.Fields(row.Reason), " "), row.Question, row.ID)
		}
		choice := ruleChoice(p)
		pageVerdict := p.RuleVerdict
		if pageVerdict == "" {
			pageVerdict = VerdictAllow
			if choice == "no" || choice == VerdictDeny {
				pageVerdict = VerdictDeny
			}
		}

		var oldest, newest, contrary, repeat decision.Record
		var decider string
		var risky bool
		for _, entry := range history {
			if !answeredApproval(entry) {
				continue
			}
			answerVerdict, _ := entry.Replay["verdict"].(string)
			if entry.Choice != choice || (answerVerdict != "" && answerVerdict != pageVerdict) {
				if contrary.ID == "" {
					contrary = entry
				}
				continue
			}
			if ruleRisk(entry) {
				risky = risky || entry.ID == row.ID
				continue
			}
			if recordRuleContext(entry) != context {
				continue
			}
			if oldest.ID == "" || entry.At.Before(oldest.At) {
				oldest = entry
			}
			if newest.ID == "" || entry.At.After(newest.At) {
				newest = entry
			}
			otherDecider := decider != "" && entry.Decider.ID != "" && decider != entry.Decider.ID
			if decider == "" {
				decider = entry.Decider.ID
			}
			if repeat.ID == "" && (otherDecider || newest.At.Sub(oldest.At) >= 24*time.Hour) {
				repeat = entry
			}
		}
		switch {
		case p.Status == kb.StatusValidated && contrary.ID != "":
			p.Status = kb.StatusCandidate
			return true, auditRuleTransition(p, contrary, ruleDemoted, history)
		case p.Status == kb.StatusCandidate && contrary.ID == "" && repeat.ID != "" && !risky && (p.RuleContext == "" || p.RuleContext == context):
			p.RuleContext = context
			p.Status = kb.StatusValidated
			return true, auditRuleTransition(p, repeat, rulePromoted, history)
		default:
			return draft, nil
		}
	})
}

// recordRuleContext reads context from both pending and decoded journal rows.
func recordRuleContext(row decision.Record) string {
	source, _ := row.Replay["source"].(string)
	switch n := row.Replay["need"].(type) {
	case *Need:
		if n != nil {
			return approvalRuleContext(source, n.Human, n.Kind, n.App)
		}
	case map[string]any:
		human, _ := n["human"].(string)
		kind, _ := n["kind"].(string)
		app, _ := n["app"].(string)
		return approvalRuleContext(source, human, kind, app)
	}
	return approvalRuleContext(source, "", "", "")
}

// approvalRuleContext carries the typed replay boundary across journals
// without putting the owner's name in a separate KB frontmatter field.
func approvalRuleContext(source, human, kind, app string) string {
	return decision.KeyOf("", []decision.Option{
		{ID: source}, {ID: strings.ToLower(strings.TrimSpace(human))}, {ID: kind}, {ID: app},
	})
}

// ruleRisk checks a journal row, whose typed need metadata has been decoded as JSON.
func ruleRisk(row decision.Record) bool {
	need, _ := row.Replay["need"].(map[string]any)
	risks, _ := need["risk"].([]any)
	for _, risk := range risks {
		if tag, ok := risk.(string); ok && nonDelegable([]string{tag}) {
			return true
		}
	}
	return false
}

// nonDelegable applies the same risk policy to replay and rule promotion.
func nonDelegable(risks []string) bool {
	for _, risk := range normTags(risks) {
		if slices.Contains(NonDelegable, risk) {
			return true
		}
	}
	return false
}

// ruleChoice reads the first line of both generated and ask-route rule pages.
func ruleChoice(p *kb.Page) string {
	answer, _, _ := strings.Cut(strings.TrimSpace(p.Body), "\n")
	choice, _, _ := strings.Cut(answer, ":")
	return strings.TrimSpace(choice)
}

// auditRuleTransition records intent before the page write. A retry uses the
// same evidence and does not append a second row for the same transition.
func auditRuleTransition(p *kb.Page, evidence decision.Record, via string, history []decision.Record) error {
	id := evidence.ID + "/" + via + "/" + firstNonEmpty(p.ID, p.Slug)
	for _, row := range history {
		if row.ID == id {
			return nil
		}
	}
	err := decision.Append(decision.Record{
		ID: id, Kind: ruleTransition, Question: evidence.Question, Options: evidence.Options,
		Choice: p.Status, Via: via, Decider: decision.Decider{ID: "bashy", Kind: "rule"},
		Reason: "Approval evidence changed the status of " + firstNonEmpty(p.ID, p.Slug),
		Ref:    evidence.ID, Links: evidence.Links, Subject: evidence.Subject,
	})
	if err != nil {
		return fmt.Errorf("ask: archive rule transition: %w — inspect the decision journal with bashy approve list", err)
	}
	return nil
}
