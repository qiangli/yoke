// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/team"
)

func teamBrowser(t *testing.T, h http.Handler, cookie *http.Cookie) (context.Context, string) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	alloc, acancel := chromedp.NewExecAllocator(context.Background(), browserOpts()...)
	t.Cleanup(acancel)
	ctx, cancel := chromedp.NewContext(alloc)
	t.Cleanup(cancel)
	ctx, tcancel := context.WithTimeout(ctx, 45*time.Second)
	t.Cleanup(tcancel)
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(1100, 900),
		network.SetCookie(sessionCookie, cookie.Value).WithDomain(u.Hostname()).WithPath("/")); err != nil {
		t.Fatal(err)
	}
	return ctx, srv.URL
}

// A-165.
func TestTeamChainInBrowser(t *testing.T) {
	e := setupTeamRoles(t)
	ctx, base := teamBrowser(t, e.h, e.owner)
	wait := func(js string) chromedp.Action {
		return chromedp.Poll(js, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second))
	}
	shot := func(name string) {
		if dir := os.Getenv("BASHY_TEST_SHOTS"); dir != "" {
			var buf []byte
			if err := chromedp.Run(ctx, chromedp.FullScreenshot(&buf, 90)); err == nil {
				_ = os.WriteFile(filepath.Join(dir, name+".png"), buf, 0o644)
			}
		}
	}
	const row = `.tm-row[data-role="%s"]`
	at := func(role string) string { return strings.Replace(row, "%s", role, 1) }
	var text string
	run := func(what string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, actions...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	run("rows", chromedp.Navigate(base+"/team/"), chromedp.Click(`[data-view="chain"]`, chromedp.ByQuery), chromedp.WaitVisible(at("assistant")+" .tm-btn", chromedp.ByQuery),
		chromedp.Text("#team-chain", &text, chromedp.ByQuery))
	for _, want := range []string{"You", currentOSUser(), "Personal assistant", "Nobody has this role.", "Steward", "Manager of Sprint 12: Private garden plan"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	for _, jargon := range []string{"vacant", "conductor", "lease", "pool", "seat", "secret-model", "epoch"} {
		if strings.Contains(strings.ToLower(text), jargon) {
			t.Fatalf("the page shows %q: %s", jargon, text)
		}
	}

	// One who cannot be chosen stays, with the reason and no button.
	run("manager choices", chromedp.Click(at("conductor:12")+" .tm-btn", chromedp.ByQuery),
		wait(`document.querySelectorAll('.tm-choice').length === 2`),
		wait(`(r => r.innerText.includes("Checks this sprint's work") && !r.querySelector('.tm-btn'))(document.querySelector('.tm-choice[data-member="silas-tm"]'))`))
	shot("team-manager-choices")

	// Nothing changes before the answer to the question.
	run("assistant", chromedp.Click(at("assistant")+" .tm-btn", chromedp.ByQuery),
		wait(`document.querySelectorAll('.tm-choice').length === 2 && !!document.querySelector('`+at("assistant")+` .tm-choice')`),
		chromedp.Click(`.tm-choice[data-member="yara-tm"] .tm-btn`, chromedp.ByQuery),
		chromedp.WaitVisible("#team-confirm", chromedp.ByQuery))
	if holder, _ := team.CurrentAssistant(); holder != "" {
		t.Fatal("changed before the owner confirmed")
	}
	run("confirm", chromedp.Click("#team-confirm-yes", chromedp.ByQuery),
		// The new list is drawn: the holder is named and the choices, which also
		// say Yara, are gone. A click before that lands where a button was.
		wait(`(r=>!r.querySelector('.tm-choice')&&!!r.querySelector('.tm-row-main .tm-name')?.textContent.includes('Yara'))(document.querySelector('`+at("assistant")+`'))`),
		wait(`document.querySelector('#team-status').innerText.includes('is now your personal assistant')`))
	if holder, _ := team.CurrentAssistant(); holder != "yara-tm" {
		t.Fatalf("assistant = %q", holder)
	}
	shot("team-chain")

	// The steward asks for the number first.
	run("steward", chromedp.Click(at("steward")+" .tm-btn", chromedp.ByQuery),
		chromedp.WaitVisible(at("steward")+` .tm-choice[data-member="yara-tm"] .tm-btn`, chromedp.ByQuery),
		chromedp.Click(at("steward")+` .tm-choice[data-member="yara-tm"] .tm-btn`, chromedp.ByQuery),
		wait(`document.querySelector('#team-confirm').innerText.includes('Type 4 to confirm')`))
	shot("team-steward-confirm")
	run("typed", chromedp.SendKeys("#team-confirm-input", "4", chromedp.ByQuery),
		chromedp.Click("#team-confirm-yes", chromedp.ByQuery),
		wait(`document.querySelector('#team-status').innerText.includes('starts as steward')`))
	if e.steward.start.Confirm != "4" {
		t.Fatalf("%+v", e.steward.start)
	}

	// A phone's record draws the same rows without a button.
	run("phone rows", chromedp.EmulateViewport(390, 800), chromedp.Evaluate(`(() => {
		const real = window.fetch;
		window.fetch = async (path, init) => {
			const res = await real(path, init);
			if (path !== 'api/team') return res;
			const data = await res.json();
			data.read_only = true;
			for (const r of data.chain) { delete r.can_change; delete r.sprint_title; }
			return new Response(JSON.stringify(data), {status: 200});
		};
	})()`, nil), wait(`document.querySelectorAll('.tm-row').length === 4`))
	shot("team-narrow")
	var wide bool
	run("narrow", chromedp.Evaluate(`document.documentElement.scrollWidth > innerWidth`, &wide))
	if wide {
		t.Fatal("the page is wider than a phone")
	}
}

// A list that arrives late never takes away the choice the person just opened.
func TestTeamChoiceSurvivesRefresh(t *testing.T) {
	e := setupTeamRoles(t)
	ctx, base := teamBrowser(t, e.h, e.owner)
	wait := func(js string) chromedp.Action {
		return chromedp.Poll(js, nil, chromedp.WithPollingTimeout(5*time.Second))
	}
	const assistant, steward = `.tm-row[data-role="assistant"]`, `.tm-row[data-role="steward"]`
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/team/"), chromedp.Click(`[data-view="chain"]`, chromedp.ByQuery),
		chromedp.WaitVisible(assistant+" .tm-btn", chromedp.ByQuery),
		// Hold every list from here until the page is told to go on.
		chromedp.Evaluate(`(() => {
			const real = window.fetch, held = new Promise(go => { window.letGo = go });
			window.fetch = async (path, init) => {
				const res = await real(path, init);
				if (path === 'api/team') { window.waiting = true; await held }
				return res;
			};
		})()`, nil),
		chromedp.Click(assistant+" .tm-btn", chromedp.ByQuery),
		chromedp.Click(assistant+` .tm-choice[data-member="yara-tm"] .tm-btn`, chromedp.ByQuery),
		chromedp.Click("#team-confirm-yes", chromedp.ByQuery),
		wait(`window.waiting === true`),
		chromedp.Click(steward+" .tm-btn", chromedp.ByQuery),
		wait(`!!document.querySelector('`+steward+` .tm-choice')`),
		chromedp.Evaluate(`window.letGo()`, nil),
		wait(`document.querySelector('`+assistant+`').innerText.includes('Yara')`),
		wait(`!!document.querySelector('`+steward+` .tm-choice[data-member="yara-tm"] .tm-btn')`)); err != nil {
		t.Fatal(err)
	}
}
