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

// "Plan with me" on a paired phone lists the requests and says where to answer.
// It offers no sign-in: none on a phone can work. The computer keeps its own.
func TestPhonePlanWithMe(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Ship the check-in hotfix?",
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
	if links != 0 || !strings.Contains(text, "Ship the check-in hotfix?") || !strings.Contains(text, "Answer them on your computer") {
		t.Errorf("phone: %d sign-in links, %q", links, text)
	}
	if text, links = open(nil, 1400); links == 0 || strings.Contains(text, "This phone") {
		t.Errorf("computer: %d sign-in links, %q", links, text)
	}
}
