//go:build verifydom

package webconsole

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/shape/verify"
	"github.com/qiangli/yoke/pkg/src"
)

func TestDOMGenieAccess(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	// The change notice belongs to automation the owner turned on.
	if err := state.SetAuto(home, true); err != nil {
		t.Fatal(err)
	}
	source, a, b, _, _, _, _, _ := historyFixture(t, home)
	opts := productionShapeOptions()
	opts.Home, opts.WorkRoot, opts.Runner = home, t.TempDir(), shapedFixtureRunner(t)
	opts.Verifier = productionVerifier{home: home, runner: verify.TrustedRunner{Bin: opts.Runner[0], Effects: []string{"read"}}}
	opts.Activator.(*productionActivator).home = home
	base, ctx, errs := domEnv(t, Options{Panels: []Panel{{Name: "notes", Label: "Notes", Path: "/notes/", ShapedSource: source, Auth: AuthSystem, Source: "registered", Available: true}}, Shape: opts})
	p := repairPrincipal(t, base)
	store, _ := state.OpenAt(home, "notes", p)
	for i, v := range []string{a, b} {
		if _, e := src.Activate(home, "notes", v, p, src.ActivateOptions{Gate: state.GateFunc(func(string, string, string) (state.EvidenceRef, error) {
			return state.EvidenceRef{Verdict: "pass"}, nil
		})}); e != nil {
			t.Fatal(e)
		}
		if e := state.StartGenie(home, "notes", p, v, v, "Compact list after three opens", false); e != nil {
			t.Fatal(e)
		}
		var text string
		c, cancel := context.WithTimeout(ctx, 22*time.Second)
		defer cancel()
		action := []string{"keep", "undo"}[i]
		if e := chromedp.Run(c, chromedp.Navigate(base+"/notes/"), chromedp.WaitVisible("#genie-change"), chromedp.Text("#genie-change", &text), chromedp.Click("#genie-"+action), chromedp.WaitNotPresent("#genie-change")); e != nil || !strings.Contains(text, "three opens") {
			t.Fatal(text, e, errs())
		}
		st, e := store.Read()
		if e != nil || st.Genie != nil || st.ActiveRevision != a || st.Lessons[v] != 1-2*i {
			t.Fatal(st, e)
		}
	}
	if len(errs()) > 0 {
		t.Fatal(errs())
	}
}
