// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/websession"
)

// Phone access shows exactly one of the Install button or the manual Add to
// Home Screen steps, and swaps the moment the browser's own install offer
// arrives or is spent — checked at a phone's own width, since this is a
// phone's own decision, not the desktop operator's.
func TestPhoneInstallAffordance(t *testing.T) {
	stubPairAddresses(t, "desk.local", testPairHost)
	path := t.TempDir() + "/pair.json"
	sessions := websession.NewStore(time.Hour, nil)
	base, ctx, errs := domEnv(t, Options{Pairing: true, PairStorePath: path, Sessions: sessions})
	token, err := sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, network.SetCookie(sessionCookie, token).WithURL(base+"/")); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/"),
		chromedp.Poll(`!!document.querySelector("#settings-btn")`, nil),
		chromedp.Click("#settings-btn", chromedp.ByQuery),
		chromedp.Click(`#phone-choices summary`, chromedp.ByQuery),
		chromedp.Poll(`!!document.querySelector("#pair-instructions-host .pair-instructions")`, nil),
	); err != nil {
		t.Fatal(err)
	}
	var hasButton bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(`!!document.querySelector("#install-btn")`, &hasButton)); err != nil || hasButton {
		t.Fatalf("install button shown before any offer: %v %v", err, hasButton)
	}

	// Simulate the browser's own install offer. A real BeforeInstallPromptEvent
	// cannot be constructed from page script, so this dispatches a plain Event
	// carrying the same prompt()/userChoice shape phone_access.js reads.
	const fireOffer = `
		window.__installed = false;
		const ev = new Event("beforeinstallprompt", {cancelable: true});
		ev.prompt = () => { window.__prompted = true; return Promise.resolve(); };
		ev.userChoice = Promise.resolve({outcome: "accepted"});
		window.dispatchEvent(ev);
	`
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(fireOffer, nil),
		chromedp.Poll(`!!document.querySelector("#install-btn")`, nil),
	); err != nil {
		t.Fatal(err)
	}
	var stillInstructions bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(`!!document.querySelector("#pair-instructions-host .pair-instructions")`, &stillInstructions)); err != nil || stillInstructions {
		t.Fatalf("manual steps still shown once the browser offered install: %v %v", err, stillInstructions)
	}

	if err := chromedp.Run(ctx,
		chromedp.Click("#install-btn", chromedp.ByQuery),
		chromedp.Poll(`window.__prompted === true`, nil),
		chromedp.Poll(`!!document.querySelector("#pair-instructions-host .pair-instructions")`, nil),
	); err != nil {
		t.Fatal(err)
	}
	var buttonAfter bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(`!!document.querySelector("#install-btn")`, &buttonAfter)); err != nil || buttonAfter {
		t.Fatalf("install button survived its own one-shot offer: %v %v", err, buttonAfter)
	}
	assertNoJSErrors(t, "Phone access install affordance", errs())
}
