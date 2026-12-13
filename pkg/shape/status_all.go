package shape

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// CandidateSummary is one non-final candidate in the across-apps view.
type CandidateSummary struct {
	ID      string    `json:"id"`
	Wish    string    `json:"wish"`
	State   string    `json:"state"`
	Updated time.Time `json:"updated"`
}

// AppStatus is one app's active shaping in the across-apps view.
type AppStatus struct {
	App        string             `json:"app"`
	Active     string             `json:"active"`
	Candidates []CandidateSummary `json:"candidates"`
}

// AllStatus is the across-apps view: every app with shaping in flight.
type AllStatus struct {
	Apps []AppStatus `json:"apps"`
}

// IsFinalState reports whether a candidate state is final and so leaves
// the across-apps view: approved, rejected, or failed.
func IsFinalState(state string) bool {
	switch state {
	case Approved, Rejected, Failed:
		return true
	}
	return false
}

// StatusAll returns the active shaping of every given app in one call:
// for each app that has a candidate not in a final state (approved,
// rejected, failed), its active revision and its non-final candidates
// (requested, running, ready, verified, and any other open state).
// Candidates are read from the candidate store once per app; the active
// revision is best-effort, because an app whose source is unavailable
// still has shaping in flight worth showing.
func StatusAll(ctx context.Context, caller Caller, services []Service) (AllStatus, error) {
	out := AllStatus{Apps: []AppStatus{}}
	for _, svc := range services {
		if err := svc.validate(caller); err != nil {
			return AllStatus{}, fmt.Errorf("shape: status across apps, app %q: %w; run `bashy shape status %s` to inspect that app", svc.App.Name, err, svc.App.Name)
		}
		cands, err := statusAllCandidates(ctx, svc, caller)
		if err != nil {
			return AllStatus{}, err
		}
		if len(cands) == 0 {
			continue
		}
		active, _ := svc.active(svc.QueuePrincipal(caller.Principal))
		out.Apps = append(out.Apps, AppStatus{App: svc.App.Name, Active: active, Candidates: cands})
	}
	sort.Slice(out.Apps, func(i, j int) bool { return out.Apps[i].App < out.Apps[j].App })
	return out, nil
}

// StatusAllApps is StatusAll over plain app registrations, for callers
// (the CLI) that enumerate apps rather than build services.
func StatusAllApps(ctx context.Context, opts Options, caller Caller, apps []App) (AllStatus, error) {
	services := make([]Service, 0, len(apps))
	for _, app := range apps {
		services = append(services, Service{App: app, Options: opts})
	}
	return StatusAll(ctx, caller, services)
}

func statusAllCandidates(ctx context.Context, svc Service, caller Caller) ([]CandidateSummary, error) {
	root, err := svc.root()
	if err != nil {
		return nil, fmt.Errorf("shape: status across apps, app %q: %w; run `bashy shape status %s` to inspect that app", svc.App.Name, err, svc.App.Name)
	}
	principal := caller.Principal
	if !svc.isBashy() {
		principal = svc.QueuePrincipal(principal)
	}
	entries, err := os.ReadDir(filepath.Join(root, svc.App.Name, PrincipalKey(principal)))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("shape: status across apps, app %q: reading candidate store: %w; run `bashy shape status %s` to inspect that app", svc.App.Name, err, svc.App.Name)
	}
	var out []CandidateSummary
	for _, entry := range entries {
		c, err := svc.Show(ctx, caller, entry.Name())
		if err != nil || IsFinalState(c.Status) {
			continue
		}
		updated := c.Created
		if dir, derr := svc.CandidateDir(caller.Principal, c.ID); derr == nil {
			if info, serr := os.Stat(filepath.Join(dir, "candidate.json")); serr == nil && info.ModTime().After(updated) {
				updated = info.ModTime().UTC()
			}
		}
		out = append(out, CandidateSummary{ID: c.ID, Wish: c.Request, State: c.Status, Updated: updated})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Updated.Equal(out[j].Updated) {
			return out[i].Updated.After(out[j].Updated)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
