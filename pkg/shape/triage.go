package shape

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/issue"
	shapestate "github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/src"
	"github.com/qiangli/yoke/pkg/todo"
	"github.com/qiangli/yoke/pkg/weave"
)

func init() {
	issue.RouteBashyTriage = routeBashyTriage
}

func routeBashyTriage(ctx context.Context, store *issue.Store, id string) (string, bool, error) {
	if store == nil {
		var err error
		store, _, err = todo.ResolveStore("", false, false, "")
		if err != nil {
			return "", false, err
		}
	}
	item, err := store.Resolve(id)
	if err != nil {
		return "", false, fmt.Errorf("route triage todo %s: %w", id, err)
	}
	if !slices.Contains(item.Labels, issue.BashySourceLabel) {
		return "", false, nil
	}
	if todo.IsClosed(item.Status) {
		return "", true, nil
	}
	card, err := (Service{App: App{Name: BashyKind}}).routeSourceTodo(ctx, store, item)
	if err != nil {
		return "", true, fmt.Errorf("route Bashy source todo %s: %w", item.ID, err)
	}
	return card, true, nil
}

func (s Service) routeSourceTodo(ctx context.Context, store *issue.Store, item *issue.Issue) (string, error) {
	home, err := s.home()
	if err != nil {
		return "", err
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(home, "shape", "source-triage.lock"), 5*time.Second,
		lockfile.Holder{Intent: "route Bashy source triage"})
	if err != nil {
		return "", err
	}
	defer lock.Release()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ref := "todo:" + item.ID
	decisions, err := shapestate.ReadAutoLog(home)
	if err != nil {
		return "", err
	}
	for _, d := range decisions {
		if d.Event == "source-triage" && d.App == s.App.Name && d.Ref == ref {
			return d.Candidate, nil
		}
	}
	level, err := s.Level(Candidate{})
	if err != nil {
		return "", err
	}
	// An unset level observes: the decision is logged and no person is
	// asked. Routine runtime reports must not become questions for people;
	// the owner opts in once (approve or auto) with a go/no-go.
	if level == "" {
		level = LevelObserve
	}
	d := shapestate.AutoDecision{Event: "source-triage", App: s.App.Name, Ref: ref, Result: level, Detail: item.Title}
	switch level {
	case LevelObserve:
	case LevelApprove:
		card, err := raiseSourceDecision(item, ref)
		if err != nil {
			return "", err
		}
		d.Candidate = card
	case LevelAuto:
		limits := ask.DefaultSupervisionLimits()
		if rules, _, err := ask.LoadRules(""); err != nil {
			return "", err
		} else if rules != nil {
			limits = rules.Supervise
		}
		if !limits.AllowsKind(item.Kind) {
			d.Result = LevelObserve
			d.Detail = fmt.Sprintf("kind %q is outside supervise.kinds in approve-rules.yaml", item.Kind)
			break
		}
		if !shapestate.AutoEnabled(home) {
			return "", shapestate.ProposeAt(home, "fix", ref, "auto-level Bashy source report: "+item.Title)
		}
		root, err := src.ResolveCheckout(home, "github.com/dhnt/bashy")
		if err != nil {
			return "", err
		}
		if _, err := weave.QueueFromTodo(root, store, item, sourceFixBrief(store.Root, item.ID)); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unknown host autonomy level %q", level)
	}
	return d.Candidate, shapestate.LogAuto(home, d)
}

func raiseSourceDecision(item *issue.Issue, ref string) (string, error) {
	key := "bashy-source-triage:" + ref
	// Recover a card already raised if writing the decision log failed.
	cards, err := ask.ListApprovals()
	if err != nil {
		return "", err
	}
	for _, card := range cards {
		if card.IsNeed() && card.Approval.Need.Key == key {
			return card.ID, nil
		}
	}
	urgency := "normal"
	if item.Priority == "p0" {
		urgency = "urgent"
	}
	r, err := ask.RaiseNeed(ask.NeedSpec{
		Kind: ask.NeedDecision, Title: "What should we do about this Bashy report? " + item.Title,
		Key: key, Refs: []string{ref}, Urgency: urgency, Deadline: time.Now().Add(24 * time.Hour),
		Options: []ask.ApprovalOption{
			{ID: "A", Name: "Have an agent investigate and propose a fix for review. This uses agent time. The proposal can be dropped."},
			{ID: "B", Name: "Have an agent look for a temporary workaround. This uses agent time and keeps the product as it is."},
			{ID: "C", Name: "Keep the report for later. This costs no agent time and leaves the problem as it is."},
		},
		Recommend: "A", Default: "C",
	})
	return r.ID, err
}

func sourceFixBrief(todoRoot, id string) string {
	return fmt.Sprintf(`From %q, run bashy research %s, check bashy kb search and recorded decisions before deciding, and cite your sources in the todo.
Find the root cause before changing code, then work in a shape copy and submit a pull request for the PR lane to merge from a branch beginning with %s, with the cause under a Markdown "Root cause" heading.
If this blocks a user, land the cheapest reversible workaround first, record it in the todo's workaround field, and file the proper fix as a linked todo.
Pick the smallest sound fix that closes the item, leave refactors, new features and extra stories out of the change, and file anything else as a backlog todo.`, todoRoot, id, issue.BashyRepairBranchPrefix)
}
