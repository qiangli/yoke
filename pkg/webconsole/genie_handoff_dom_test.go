// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/meet"
)

// TestDOMGenieHandsOffToPickedAgent drives the Shape form's picker in a real
// browser: the list comes from the server, a wish sent to a picked agent
// becomes a shape request the form follows, the agent's candidate appears
// with its Approve button, and the approval is shown. No script may throw.
func TestDOMGenieHandsOffToPickedAgent(t *testing.T) {
	t.Setenv("USER", "host-owner")
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_COORD_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	source := newNotesSource(t)
	notes := Panel{Name: "notes", Label: "Notes", Path: "/notes/", ShapedSource: source,
		Auth: AuthSystem, Source: "registered", Available: true}
	base, ctx, errors := domEnv(t, Options{Panels: []Panel{notes},
		Shape: ShapeOptions{Home: t.TempDir(), WorkRoot: t.TempDir(), Delegate: &fakeShaper{}}})

	// The loopback owner is the host's person. Their assistant has connected
	// through the gateway, so the server offers it.
	owner := meet.HostHuman()
	st, err := meet.ShapeRoom("notes", owner, "")
	if err != nil {
		t.Fatal(err)
	}
	helper := meet.ShapeParty{Member: owner, Client: "helper", ClientID: "client-1"}
	if _, err := meet.GatewayRoom(owner, helper.Client, helper.ClientID, "room_brief", st.ID, "", 0); err != nil {
		t.Fatal(err)
	}

	until := func(expr string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			var ok bool
			if err := chromedp.Run(ctx, chromedp.Evaluate(expr, &ok)); err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
			if time.Now().After(deadline) {
				var panel string
				_ = chromedp.Run(ctx, chromedp.Evaluate(`(document.querySelector('[data-bashy-genie-panel]') || {}).innerText || ''`, &panel))
				t.Fatalf("never true: %s\npanel: %s", expr, panel)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	const who = `document.querySelector('[data-bgn-who] select')`
	const box = `document.querySelector('[data-bgn-handoff]')`

	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/notes/"),
		chromedp.WaitVisible(`[data-bashy-genie-btn]`),
		chromedp.Click(`[data-bashy-genie-btn]`),
		chromedp.WaitVisible(`[data-bashy-genie-panel] textarea`),
	); err != nil {
		t.Fatal(err)
	}
	// The picker row is there from the start, so nothing below it moves; it
	// is enabled once the server's list arrives: Genie first, then the
	// person's assistant under its group.
	until(`!!` + who + ` && !document.querySelector('[data-bgn-who]').hidden && !` + who + `.disabled`)
	until(who + `.options[0].value === '' && [...` + who + `.options].some(o => o.value === 'assistant:helper' && o.parentElement.label === 'My assistants')`)
	if err := chromedp.Run(ctx,
		chromedp.SetValue(`[data-bgn-who] select`, "assistant:helper"),
		chromedp.SendKeys(`[data-bashy-genie-panel] textarea`, "a bigger title"),
		chromedp.Click(`[data-bashy-genie-panel] .bgn-p`),
	); err != nil {
		t.Fatal(err)
	}
	until(box + `.getAttribute('data-state') === 'open' && !` + box + `.hidden && ` + box + `.textContent.includes('Waiting for it to claim')`)

	// The assistant pulls the request, claims it and posts a candidate.
	brief, err := meet.ShapeRequestsFor(st.ID, helper)
	if err != nil || len(brief.ForYou) != 1 || brief.ForYou[0].Note != "a bigger title" {
		t.Fatalf("the assistant's pull: %+v, %v", brief, err)
	}
	id := brief.ForYou[0].ID
	if _, err := meet.ShapeRequestClaim(st.ID, id, helper); err != nil {
		t.Fatal(err)
	}
	until(box + `.getAttribute('data-state') === 'claimed'`)
	if _, err := meet.ShapeRequestCandidate(st.ID, id, helper, "c1", "title is 2rem"); err != nil {
		t.Fatal(err)
	}
	until(box + `.getAttribute('data-state') === 'candidate' && ` + box + `.textContent.includes('c1') && !!` + box + `.querySelector('[data-bgn-handoff-approve]')`)
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-handoff-approve]`)); err != nil {
		t.Fatal(err)
	}
	until(box + `.getAttribute('data-state') === 'approved' && !` + box + `.querySelector('button')`)
	if got, err := meet.ShapeRequestGet(st.ID, id, meet.ShapeParty{Member: owner}); err != nil || got.State != meet.ShapeApproved {
		t.Fatalf("the record after the click: %+v, %v", got, err)
	}
	assertNoJSErrors(t, "shape hand-off", errors())
}

// TestDOMGenieOpensTheRequestInMyAssistant drives "Open in my assistant" in a
// real browser against a fake assistant page. Where the host's entry names a
// prefill parameter the page opens in a new tab with the message in its
// composer; where it names none the message is copied and the page opens
// bare, with the one-line hint. In both cases nothing is sent to the
// assistant: the person presses send there.
func TestDOMGenieOpensTheRequestInMyAssistant(t *testing.T) {
	t.Setenv("USER", "host-owner")
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_COORD_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	// The fake assistant: its own script puts ?q= in the composer, as an
	// assistant with a prefill parameter does. Anything but a page load
	// would be a send.
	var sends atomic.Int32
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			sends.Add(1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><title>assistant</title><form method="post"><textarea id="composer"></textarea><button>Send</button></form>
<script>document.getElementById("composer").value = new URLSearchParams(location.search).get("q") || "";</script>`))
	}))
	t.Cleanup(vendor.Close)
	meet.SetShapeLaunchers(func() []meet.ShapeLauncher {
		return []meet.ShapeLauncher{
			{Clients: []string{"helper"}, URL: vendor.URL + "/new", Prefill: "q"},
			{Clients: []string{"paster"}, URL: vendor.URL + "/chat"},
		}
	})
	t.Cleanup(func() { meet.SetShapeLaunchers(nil) })

	source := newNotesSource(t)
	notes := Panel{Name: "notes", Label: "Notes", Path: "/notes/", ShapedSource: source,
		Auth: AuthSystem, Source: "registered", Available: true}
	base, ctx, errors := domEnv(t, Options{Panels: []Panel{notes},
		Shape: ShapeOptions{Home: t.TempDir(), WorkRoot: t.TempDir(), Delegate: &fakeShaper{}}})
	owner := meet.HostHuman()
	st, err := meet.ShapeRoom("notes", owner, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"helper", "paster"} {
		if _, err := meet.GatewayRoom(owner, c, "client-"+c, "room_brief", st.ID, "", 0); err != nil {
			t.Fatal(err)
		}
	}

	until := func(expr string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			var ok bool
			if err := chromedp.Run(ctx, chromedp.Evaluate(expr, &ok)); err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
			if time.Now().After(deadline) {
				var panel string
				_ = chromedp.Run(ctx, chromedp.Evaluate(`(document.querySelector('[data-bashy-genie-panel]') || {}).innerText || ''`, &panel))
				t.Fatalf("never true: %s\npanel: %s", expr, panel)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	// opened waits for the tab the click opened and returns its address and
	// what its composer holds.
	opened := func(prefix string) (string, string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			targets, err := chromedp.Targets(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, info := range targets {
				if info.Type != "page" || !strings.HasPrefix(info.URL, prefix) {
					continue
				}
				tab, cancel := chromedp.NewContext(ctx, chromedp.WithTargetID(info.TargetID))
				defer cancel()
				var composer string
				if err := chromedp.Run(tab, chromedp.WaitReady(`#composer`), chromedp.Value(`#composer`, &composer)); err != nil {
					t.Fatal(err)
				}
				if err := chromedp.Run(tab, target.CloseTarget(info.TargetID)); err != nil {
					t.Logf("closing the assistant tab: %v", err)
				}
				return info.URL, composer
			}
			if time.Now().After(deadline) {
				var seen []string
				for _, info := range targets {
					seen = append(seen, info.Type+" "+info.URL)
				}
				t.Fatalf("no tab opened at %s: %s", prefix, strings.Join(seen, ", "))
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	const box = `document.querySelector('[data-bgn-handoff]')`
	const hint = `document.querySelector('[data-bgn-handoff-hint]')`
	ask := func(choice, wish string) *meet.ShapeLaunch {
		t.Helper()
		if err := chromedp.Run(ctx,
			chromedp.SetValue(`[data-bgn-who] select`, choice),
			chromedp.SendKeys(`[data-bashy-genie-panel] textarea`, wish),
			chromedp.Click(`[data-bashy-genie-panel] .bgn-p`),
		); err != nil {
			t.Fatal(err)
		}
		brief, err := meet.ShapeRequestsFor(st.ID, meet.ShapeParty{Member: owner})
		for deadline := time.Now().Add(20 * time.Second); err == nil && time.Now().Before(deadline); brief, err = meet.ShapeRequestsFor(st.ID, meet.ShapeParty{Member: owner}) {
			for _, r := range brief.Yours {
				if r.Note == wish {
					until(box + `.getAttribute('data-state') === 'open' && !!` + box + `.querySelector('[data-bgn-handoff-open]') && ` + hint + `.textContent === ''`)
					return meet.ShapeLaunchFor(r)
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("the request for %q never appeared: %v", wish, err)
		return nil
	}

	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/notes/"),
		chromedp.WaitVisible(`[data-bashy-genie-btn]`),
		chromedp.Click(`[data-bashy-genie-btn]`),
		chromedp.WaitVisible(`[data-bashy-genie-panel] textarea`),
		// Record what the page copies instead of writing the clipboard of
		// the machine the test runs on.
		chromedp.Evaluate(`window.__copied = []; navigator.clipboard.writeText = async (t) => { window.__copied.push(t); }; true`, nil),
	); err != nil {
		t.Fatal(err)
	}
	until(`[...document.querySelector('[data-bgn-who] select').options].some(o => o.value === 'assistant:paster')`)

	// Prefill: the assistant's page receives the message in its composer.
	launch := ask("assistant:helper", "a bigger title")
	if launch == nil || !launch.Prefilled || !strings.Contains(launch.Text, st.ID) {
		t.Fatalf("launch: %+v", launch)
	}
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-handoff-open]`)); err != nil {
		t.Fatal(err)
	}
	at, composer := opened(vendor.URL + "/new")
	if at != launch.URL || composer != launch.Text {
		t.Fatalf("the assistant opened at %s with %q; want %s with %q", at, composer, launch.URL, launch.Text)
	}
	until(hint + `.textContent.includes('press send')`)
	var copied int
	if err := chromedp.Run(ctx, chromedp.Evaluate(`window.__copied.length`, &copied)); err != nil || copied != 0 {
		t.Fatalf("a prefilled launch also copied (%d): %v", copied, err)
	}

	// No prefill: the message is copied, the page opens bare, the hint says paste.
	launch = ask("assistant:paster", "a smaller footer")
	if launch == nil || launch.Prefilled {
		t.Fatalf("launch: %+v", launch)
	}
	if err := chromedp.Run(ctx, chromedp.Click(`[data-bgn-handoff-open]`)); err != nil {
		t.Fatal(err)
	}
	at, composer = opened(vendor.URL + "/chat")
	if at != vendor.URL+"/chat" || composer != "" {
		t.Fatalf("the bare page opened at %s with %q", at, composer)
	}
	until(`window.__copied.length === 1 && ` + hint + `.textContent.includes('Paste it into paster')`)
	var text string
	if err := chromedp.Run(ctx, chromedp.Evaluate(`window.__copied[0]`, &text)); err != nil || text != launch.Text {
		t.Fatalf("copied %q, want %q: %v", text, launch.Text, err)
	}

	if n := sends.Load(); n != 0 {
		t.Fatalf("%d request(s) were sent to the assistant; the person sends, never the page", n)
	}
	assertNoJSErrors(t, "open in my assistant", errors())
}
