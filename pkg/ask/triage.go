package ask

import (
	"context"
	"fmt"
	"strings"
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
	r, err := RaiseNeed(NeedSpec{
		Kind: kind, Title: title, Refs: []string{ref}, Urgency: urgency, App: app, Labels: labels, Tier: tier,
		Key: kind + "\x00" + ref + "\x00" + strings.TrimSpace(title),
	})
	if err != nil {
		return "", err
	}
	return r.ID, nil
}
