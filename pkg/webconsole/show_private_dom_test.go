// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/qiangli/yoke/pkg/websession"
)

// The Sprint page's switch "Show private": on by default, and the owner sees
// everything; off, the page and its document hold no private word, at the
// width of a computer and of a phone; the choice is remembered in the browser
// and the Team page has it too.
func TestDOMShowPrivateSwitch(t *testing.T) {
	s := newShowPrivateStore(t)
	s.serve(t) // the board is collected from the store
	// A signed-in owner, so that the Team page shows its record and not the
	// sign-in state.
	sessions := websession.NewStore(time.Hour, nil)
	tok, err := sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}
	base, ctx, errs := domEnv(t, Options{Sessions: sessions})
	shots := os.Getenv("PRIVSWITCH_SHOTS")
	shot := func(name string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			if shots == "" {
				return nil
			}
			var buf []byte
			if err := chromedp.FullScreenshot(&buf, 90).Do(ctx); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(shots, name+".png"), buf, 0o644)
		})
	}
	const sprints = `document.getElementById("bd-sprints").textContent`
	for _, size := range []struct {
		name  string
		width int64
	}{{"computer", 1280}, {"phone", 390}} {
		var on, off, offDoc, team, foundOn, foundOff, onAgain string
		var checkedOn, checkedOff, teamChecked, teamSignedOut bool
		// search types a word into the page's search box and reads the cards.
		search := func(into *string) chromedp.Action {
			return chromedp.Tasks{
				chromedp.WaitReady("#bd-filter-q", chromedp.ByQuery),
				chromedp.Evaluate(`(() => { const q = document.getElementById("bd-filter-q"); q.value = "`+showPrivateSecret+`"; q.dispatchEvent(new Event("input", {bubbles: true})); })()`, nil),
				chromedp.Sleep(200 * time.Millisecond),
				chromedp.Evaluate(sprints, into),
				chromedp.Evaluate(`(() => { const q = document.getElementById("bd-filter-q"); q.value = ""; q.dispatchEvent(new Event("input", {bubbles: true})); })()`, nil),
				chromedp.Sleep(200 * time.Millisecond),
			}
		}
		if err := chromedp.Run(ctx,
			network.SetCookie(sessionCookie, tok).WithURL(base).WithPath("/"),
			chromedp.EmulateViewport(size.width, 900),
			chromedp.Navigate(base+"/sprint/"),
			chromedp.Evaluate(`localStorage.removeItem("bashy.showPrivate"); localStorage.removeItem("bashy.board.filter")`, nil),
			chromedp.Navigate(base+"/sprint/"),
			chromedp.Poll(sprints+`.includes("Open demo sprint")`, nil),
			chromedp.Evaluate(`document.getElementById("f-private").checked`, &checkedOn),
			chromedp.Evaluate(`document.documentElement.innerText`, &on),
			shot("sprint-"+size.name+"-show-private-on"),
			search(&foundOn),
			chromedp.Click("#f-private", chromedp.ByQuery),
		); err != nil {
			t.Fatalf("%s: %v", size.name, err)
		}
		// The click reloads the page; open it again, as a later visit does.
		if err := chromedp.Run(ctx,
			chromedp.Sleep(300*time.Millisecond),
			chromedp.Navigate(base+"/sprint/"),
			chromedp.Poll(`document.documentElement.dataset.facet === "visitor" && `+sprints+`.includes("Open demo sprint")`, nil),
			chromedp.Evaluate(`document.getElementById("f-private").checked`, &checkedOff),
			chromedp.Evaluate(`document.documentElement.innerText`, &off),
			chromedp.Evaluate(`document.documentElement.outerHTML`, &offDoc),
			shot("sprint-"+size.name+"-show-private-off"),
			search(&foundOff),
			chromedp.Navigate(base+"/team/"),
			chromedp.WaitReady("#team-private-box", chromedp.ByQuery),
			chromedp.Sleep(500*time.Millisecond),
			chromedp.Evaluate(`!document.getElementById("team-signin").hidden`, &teamSignedOut),
			chromedp.Evaluate(`document.getElementById("team-private-box").checked`, &teamChecked),
			chromedp.Evaluate(`document.documentElement.outerHTML`, &team),
			shot("team-"+size.name+"-show-private-off"),
			chromedp.Click("#team-private-box", chromedp.ByQuery),
		); err != nil {
			t.Fatalf("%s: %v", size.name, err)
		}
		var back bool
		if err := chromedp.Run(ctx,
			chromedp.Sleep(300*time.Millisecond),
			chromedp.Navigate(base+"/team/"),
			chromedp.WaitReady("#team-private-box", chromedp.ByQuery),
			chromedp.Sleep(500*time.Millisecond),
			chromedp.Evaluate(`document.getElementById("team-private-box").checked && localStorage.getItem("bashy.showPrivate") === "1"`, &back),
			shot("team-"+size.name+"-show-private-on"),
			// On again, back on the Sprint page: the owner's whole view returns.
			chromedp.Navigate(base+"/sprint/"),
			chromedp.Poll(sprints+`.includes("`+showPrivateSecret+` private sprint")`, nil),
			chromedp.Evaluate(`document.documentElement.innerText`, &onAgain),
		); err != nil {
			t.Fatalf("%s: %v", size.name, err)
		}
		if teamSignedOut {
			t.Errorf("%s: the Team page shows the sign-in state to a signed-in owner", size.name)
		}
		if !strings.Contains(foundOn, showPrivateSecret) {
			t.Errorf("%s: switch on, a search for the private word finds nothing: %q", size.name, foundOn)
		}
		if strings.Contains(foundOff, showPrivateSecret) || strings.Contains(foundOff, "Open demo sprint") {
			t.Errorf("%s: switch off, a search for the private word finds something: %q", size.name, foundOff)
		}
		if !strings.Contains(onAgain, showPrivateSecret+" hidden story") && !strings.Contains(onAgain, showPrivateSecret+" private sprint") {
			t.Errorf("%s: on, off, on: the owner's whole view is not back", size.name)
		}
		if !checkedOn || !strings.Contains(on, showPrivateSecret+" private sprint") {
			t.Errorf("%s: the switch is not on by default, or the owner does not see the private sprint (checked %v)", size.name, checkedOn)
		}
		if !back {
			t.Errorf("%s: the Team page's switch does not turn private back on", size.name)
		}
		if checkedOff || teamChecked {
			t.Errorf("%s: the choice is not remembered: Sprint page %v, Team page %v", size.name, checkedOff, teamChecked)
		}
		for what, text := range map[string]string{"the Sprint page": off, "the Sprint page's document": offDoc, "the Team page's document": team} {
			if i := strings.Index(text, showPrivateSecret); i >= 0 {
				t.Errorf("%s, switch off, %s holds the secret word: …%s…", size.name, what, text[max(0, i-80):min(len(text), i+60)])
			}
			for _, id := range s.private {
				if strings.Contains(text, id) {
					t.Errorf("%s, switch off, %s holds the id of a private story %s", size.name, what, id)
				}
			}
		}
		if !strings.Contains(off, "Open demo sprint") {
			t.Errorf("%s: the public sprint is not on the page with the switch off", size.name)
		}
		assertNoJSErrors(t, fmt.Sprintf("show private (%s)", size.name), errs())
	}
}
