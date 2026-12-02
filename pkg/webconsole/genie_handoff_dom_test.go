// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"testing"
	"time"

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
