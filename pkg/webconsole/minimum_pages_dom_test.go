// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/fleet"
)

// The minimum a person needs in a web browser, also away from the computer: the
// chat, Team and Sprint. One person signed in with a paired device goes through
// all three by the links and icons of the top bar, on a phone and on a large
// screen: adds a member, gives it work in the chat, answers a request on Sprint,
// stops the work and removes the member.
func TestMinimumPagesFromAwayEndToEnd(t *testing.T) {
	for _, width := range []int64{390, 1440} {
		t.Run(strconv.FormatInt(width, 10), func(t *testing.T) { minimumPages(t, width) })
	}
}

func minimumPages(t *testing.T, width int64) {
	phoneWorkBoard(t)
	isolateNeedsStore(t)
	site := t.TempDir()
	t.Setenv("BASHY_APPS_DIR", t.TempDir())
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("<!doctype html><title>Today</title>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := fleet.New(fleet.WithAppValidate(ValidateRegisteredApp)).SaveApp(fleet.App{Name: "today", Label: "Today", Type: fleet.AppTypeSite, Source: site}); err != nil {
		t.Fatal(err)
	}
	// The real door for phones: its own listener, network and device checks.
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	f := &phoneFixture{t: t, lan: "http://" + net.JoinHostPort("localhost", strconv.Itoa(port)), netID: "network-a", auth: true}
	f.start(port)
	defer f.stop()
	c, away := teamPhoneCookie(t, f.s, "today", "team", "sprint"), "http://"+phoneHost(f)
	f.allow(200) // the door opens only once a device is paired
	f.check(true)
	// What the computer itself has on record.
	work := func(member string) (task string, there bool) {
		t.Helper()
		pool, err := teamPoolOpen(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		names, sessions, err := pool.Inventory()
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range sessions {
			if x.Agent.Name == member && x.Request != nil {
				task = x.Request.Task
			}
		}
		return task, slices.Contains(names, member)
	}
	opts := browserOpts()
	if runtime.GOOS == "linux" { // Chrome's socket needs a short path
		dir, err := os.MkdirTemp("/tmp", "phone-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		opts = append(opts, chromedp.Env("TMPDIR="+dir))
	}
	a, done := chromedp.NewExecAllocator(context.Background(), opts...)
	defer done()
	ctx, cancel := chromedp.NewContext(a)
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, 50*time.Second)
	defer stop()
	if err := chromedp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	wait := func(js string) chromedp.Action {
		return chromedp.Poll(`!!(`+js+`)`, nil, chromedp.WithPollingTimeout(8*time.Second))
	}
	at := func(path string) chromedp.Action {
		return wait(`location.pathname==='` + path + `'&&document.readyState==='complete'&&document.documentElement.scrollWidth<=innerWidth`)
	}
	defer func() {
		var got string
		if t.Failed() && chromedp.Run(ctx, chromedp.Evaluate(`[location.pathname,document.readyState,document.documentElement.scrollWidth,innerWidth,document.querySelector('#top-needs')?.innerText].join(' | ')`, &got)) == nil {
			t.Log("stood at: " + got)
		}
	}()
	r := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedApproval, Title: "Order the seeds?"})

	// Apps: the count is there, and Team is one step away.
	useChat(t, ctx, chromedp.EmulateViewport(width, 844), network.SetCookie(sessionCookie, c.Value).WithURL(away+"/"),
		chromedp.Navigate(away+"/"), at("/"), wait(`document.querySelector('#top-needs')?.innerText.includes('Order the seeds?')`), chromedp.Sleep(600*time.Millisecond), // the first readings redraw the tiles
		navigatePhone(`.tile[data-app=team]`))
	useChat(t, ctx, at("/team/"), seeChat("Yara"), phoneClick("#team-add-btn"), phoneClick("#team-picker [data-member=silas-tm] .tm-btn"), phoneClick("#team-confirm-yes"),
		wait(`[...document.querySelectorAll('.tm-card')].some(c=>c.querySelector('.tm-actions')&&c.innerText.includes('Silas'))`))
	// The chat, by its icon: Silas gets work on the Orchard sprint.
	useChat(t, ctx, navigatePhone("#chat-btn"))
	useChat(t, ctx, at("/today/"), wait(`document.querySelector('#today-needs .bd-need')`), seeChat("Start and send"), layoutStill("#today-chat-agent"), phoneClick("#today-chat-agent"), chromedp.Click(`//*[@id="today-chat-people"]//button[contains(.,"Silas")]`, chromedp.BySearch),
		phoneClick("#today-chat-sprint"), seeChat("Orchard"), clickChat("Orchard"), typeChat("Water plants"), phoneClick("#today-chat-send"),
		wait(`performance.getEntriesByType("resource").some(r=>r.name.endsWith('/api/today/chat/session')&&r.responseStatus===201)`))
	if task, there := work("silas-tm"); task != "Water plants" || !there {
		t.Fatalf("Silas has the work %q, on the team: %v", task, there)
	}
	// Sprint, from the box on Apps: the owner allows the request.
	useChat(t, ctx, navigatePhone("#all-apps-btn"))
	useChat(t, ctx, at("/"), wait(`document.querySelector('#top-needs')?.innerText.includes('1 open request')`), navigatePhone("#top-needs button.plan"))
	useChat(t, ctx, at("/sprint/"), wait(`document.querySelector('#bd-needs .bd-need')?.innerText.includes('Order the seeds?')`), phoneClick("#bd-needs .bd-need .acts button"),
		wait(`!document.querySelector('#bd-needs .bd-need')`))
	if d, ok := ask.LoadDecision(r.ID); !ok || !d.Allowed() {
		t.Fatalf("the answer from the browser: %v %+v", ok, d)
	}
	// Back to Team by the header; nothing waits any more.
	useChat(t, ctx, navigatePhone(`.page-links > a[data-app=team]`))
	useChat(t, ctx, at("/team/"), wait(`document.querySelector('#top-needs')?.dataset.severity==='none'`),
		phoneClick("#team-views [data-view=members]"), // with someone at work the page opens on Assignments
		clickChat("Stop"), seeChat("Stop Silas on Sprint 6?"), phoneClick("#team-confirm-yes"), wait(`![...document.querySelectorAll('.tm-actions button')].some(b=>b.innerText==='Stop')`),
		chromedp.Click(`//*[contains(@class,'tm-card') and contains(.,'Silas')]//button[.='Remove']`, chromedp.BySearch), phoneClick("#team-confirm-yes"), wait(`!document.querySelector('#team-list').innerText.includes('Silas')`))
	if task, there := work("silas-tm"); task != "" || there {
		t.Fatalf("after Remove: work %q, on the team: %v", task, there)
	}
}
