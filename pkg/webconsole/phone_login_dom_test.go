//go:build verifydom

package webconsole

import (
	"net/http"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/ask"
)

// "Plan with me" works on the owner's paired phone: it answers there, with no
// sign-in. A phone paired for someone else only reads. The computer keeps its
// own sign-in.
func TestPhonePlanWithMe(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	r := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Ship the check-in hotfix?",
		Options: []ask.ApprovalOption{{ID: "ship", Name: "Ship now"}, {ID: "hold"}}})
	f, run := phoneBrowser(t)
	c := teamPhoneCookie(t, f.s, "today", "sprint", "meet")
	open := func(c *http.Cookie, w int64) (text string, links int) {
		steps := []chromedp.Action{chromedp.EmulateViewport(w, 844), network.ClearBrowserCookies()}
		if c != nil {
			steps = append(steps, network.SetCookie(sessionCookie, c.Value).WithURL(f.local.URL+"/"))
		}
		run(append(steps, chromedp.Navigate(f.local.URL+"/sprint/"),
			chromedp.WaitVisible(`bashy-needs[data-severity]`, chromedp.ByQuery),
			phoneClick(`bashy-needs button.plan`),
			chromedp.WaitVisible(`#bd-needs .bd-need`, chromedp.ByQuery),
			chromedp.Text(`#bd-needs`, &text, chromedp.ByQuery),
			chromedp.Evaluate(`document.querySelectorAll('#bd-plan a[href*="login"]').length`, &links))...)
		return
	}
	text, links := open(c, 390)
	if links != 0 || !strings.Contains(text, "Ship the check-in hotfix?") || strings.Contains(text, "on your computer") {
		t.Errorf("phone: %d sign-in links, %q", links, text)
	}
	run(chromedp.Poll(`document.querySelector('#bd-plan-agenda').textContent && !document.querySelector('#bd-plan-agenda').textContent.includes('Reading')`, nil))
	var agenda string
	run(chromedp.Text(`#bd-plan-agenda`, &agenda, chromedp.ByQuery))
	if strings.Contains(agenda, "not shown") {
		t.Errorf("phone agenda: %q", agenda)
	}
	other := teamPhoneCookie(t, f.s, "today", "sprint", "meet")
	if err := f.s.pairing.mutate(func(st *pairState) error {
		d := &st.Devices[len(st.Devices)-1]
		d.Principal = "guest"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if text, links = open(other, 390); links != 0 || !strings.Contains(text, "Answer them on your computer") {
		t.Errorf("guest phone: %d sign-in links, %q", links, text)
	}
	if text, links = open(nil, 1400); links == 0 || strings.Contains(text, "This phone") {
		t.Errorf("computer: %d sign-in links, %q", links, text)
	}
	open(c, 390)
	run(phoneClick(`#bd-needs .acts button.opt`), chromedp.Poll(`!document.querySelector('#bd-needs .bd-need')`, nil))
	if d, ok := ask.LoadDecision(r.ID); !ok || !d.Allowed() || d.OptionID != "ship" {
		t.Fatalf("the phone's answer: %v %+v", ok, d)
	}
}
