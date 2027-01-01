package src

import (
	"time"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/shape/state"
	srchome "github.com/qiangli/yoke/pkg/src/home"
)

// Removing an unused registration preserves its Git history and any data.
// A changed or replaced registration no longer belongs to the duty.
func undoGenieApp(home, app, p string, s *state.Store, st state.State, retire bool) (ActivateResult, error) {
	start := time.Now()
	cat := fleet.New(fleet.WithoutCloudOverlay())
	a, ok := cat.App(app)
	if home != Home() || !ok || !a.IsShaped() || a.Source != srchome.LocalCheckout(home, app) || st.Genie.Idea != app {
		return ActivateResult{}, ErrStaleBase
	}
	if rev, e := ygit.ResolveCommit(a.Source, "HEAD"); e != nil || rev != st.ActiveRevision {
		return ActivateResult{}, ErrStaleBase
	}
	// Ask the boundary before the registration goes.
	change := state.Switch{Repo: a.Source}
	if e := s.CheckActive("", change); e != nil {
		return ActivateResult{}, e
	}
	if e := cat.RemoveApp(app); e != nil {
		return ActivateResult{}, e
	}
	outcome := "reverted"
	if retire {
		outcome = "retired"
	}
	out := ActivateResult{Removed: true, Previous: st.ActiveRevision, App: app, Principal: p}
	st.FinishGenie(outcome)
	if err := s.SetActive(st, "", change); err != nil {
		return out, err
	}
	out.RevertNS = time.Since(start).Nanoseconds()
	return out, state.LogAuto(home, state.AutoDecision{Source: "genie", App: app, Principal: p, Event: "undo", Result: outcome, Rev: out.Previous, RevertNS: out.RevertNS})
}
