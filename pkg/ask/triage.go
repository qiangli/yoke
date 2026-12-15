package ask

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/issue"
)

// RaiseTriage raises the routing request for one filed todo (Sprint 812).
//
// Tier names the priority rule from the plan: "p0"/"runtime" is a runtime
// failure, which is already shaping, so it only notifies the chain as an
// urgent info need; "bug"/"p1" is triaged at normal urgency and
// "feature"/"p2" at low urgency. Any other tier is an ordinary triage
// request. A non-empty urgency overrides the tier default for a triage
// request; a runtime notice is always urgent. The todo is referenced as
// todo:ID, and re-raising the same todo and title returns the first
// undecided request.
func RaiseTriage(ctx context.Context, todoID, title, tier, urgency string) (string, error) {
	return RaiseTriageApp(ctx, "", todoID, title, tier, urgency, nil)
}

// RaiseTriageApp is RaiseTriage for a request filed against a shaped app:
// the app and labels feed the owner rules (pkg/ask rules.go), which govern
// app-scoped requests only.
func RaiseTriageApp(ctx context.Context, app, todoID, title, tier, urgency string, labels []string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ref := strings.TrimSpace(todoID)
	if ref == "" {
		return "", fmt.Errorf("approve: triage needs a todo id")
	}
	if !strings.HasPrefix(ref, "todo:") {
		ref = "todo:" + ref
	}
	if app == "" {
		store := issue.TriageStore(ctx)
		explicit := slices.Contains(labels, issue.BashySourceLabel)
		if issue.RouteBashyTriage != nil && (store != nil || explicit) {
			if id, handled, err := issue.RouteBashyTriage(ctx, store, strings.TrimPrefix(ref, "todo:")); handled || err != nil {
				return id, err
			}
		}
		if explicit {
			return "", fmt.Errorf("approve: Bashy source triage requires a labeled todo and the host router")
		}
	}
	kind := NeedTriage
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "p0", "runtime", "runtime-error":
		kind, urgency = NeedInfo, "urgent"
	case "bug", "p1":
		if urgency == "" {
			urgency = "normal"
		}
	case "feature", "p2":
		if urgency == "" {
			urgency = "low"
		}
	}
	// An ID alone cannot distinguish identical reports in different lists.
	key := kind + "\x00" + ref + "\x00" + strings.TrimSpace(title)
	var dir string
	if st := issue.TriageStore(ctx); st != nil && kind == NeedTriage {
		var err error
		dir, err = filepath.Abs(st.Dir())
		if err != nil {
			return "", err
		}
		key += "\x00" + dir
	}
	r, err := RaiseNeed(NeedSpec{
		todoDir: dir,
		Kind:    kind, Title: title, Refs: []string{ref}, Urgency: urgency, App: app, Labels: labels, Tier: tier,
		Key: key,
	})
	if err != nil {
		return "", err
	}
	return r.ID, nil
}
