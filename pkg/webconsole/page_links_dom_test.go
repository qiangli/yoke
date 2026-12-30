// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

// The header shows as many apps as fit, the starred ones first, and "…" lists
// them all. The star is the Apps page's own.
func TestPageLinksStarredAndAll(t *testing.T) {
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess},
		{Name: "inbox", Label: "Inbox", Path: "/inbox/", Available: true, Mode: atlas.WebInProcess},
		{Name: "mb", Label: "Messages", Path: "/mb/", Available: true, Mode: atlas.WebInProcess},
		{Name: "gone", Label: "<b>Gone</b>", Path: "/gone/", Mode: atlas.WebInProcess},
	}}, nil)
	wait := func(js string) chromedp.Action {
		return chromedp.Poll(js, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(6*time.Second))
	}
	run := func(what string, a ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, a...); err != nil {
			var got string
			_ = chromedp.Run(ctx, chromedp.Evaluate(`JSON.stringify([innerWidth,document.querySelector('.page-links').clientWidth,[...document.querySelector('.page-links').children].map(c=>c.textContent.slice(0,8)+c.getBoundingClientRect().width)])`, &got))
			t.Fatalf("%s: %v; header %q", what, err, got)
		}
	}
	shot := func(name string) {
		if dir := os.Getenv("BASHY_TEST_SHOTS"); dir != "" {
			var buf []byte
			if chromedp.Run(ctx, chromedp.CaptureScreenshot(&buf)) == nil {
				_ = os.WriteFile(filepath.Join(dir, name+".png"), buf, 0o644)
			}
		}
	}
	top := func(want string) chromedp.Action {
		return wait(`[...document.querySelectorAll('.page-links > a')].map(a=>a.textContent).join()==='` + want + `'`)
	}
	open := chromedp.Click(".page-more summary", chromedp.ByQuery)
	star := func(app string) chromedp.Action {
		return chromedp.Click(`.page-row:has(a[data-app="`+app+`"]) button`, chromedp.ByQuery)
	}

	run("usual three", chromedp.EmulateViewport(1200, 800), chromedp.Navigate(base+"/today/"), top("Brief,Sprint,Team"), open,
		wait(`[...document.querySelectorAll('.page-row a')].map(a=>a.textContent).join()==='Brief,Inbox,Messages,Sprint,Team'`))
	run("star", star("inbox"), top("Inbox,Brief,Sprint,Team"), wait(`document.querySelector('.page-more').open`))
	shot("links-menu")
	run("escape", chromedp.KeyEvent("\x1b"), wait(`!document.querySelector('.page-more').open`))
	// The same links on the other pages, with the open page marked.
	run("sprint page", chromedp.Navigate(base+"/sprint/"), top("Inbox,Brief,Sprint,Team"), wait(`document.querySelector('.page-links > a[aria-current]').textContent==='Sprint'`))
	run("team page", chromedp.Navigate(base+"/team/"), top("Inbox,Brief,Sprint,Team"))
	run("apps page has the star", chromedp.Navigate(base+"/"), chromedp.WaitVisible(`.tile[data-app=inbox]`, chromedp.ByQuery),
		wait(`JSON.parse(localStorage.getItem('bashy.apps.config')).favorites.join()==='inbox'`))
	// Too narrow for all four: the last ones go, "…" stays, and they come back.
	run("narrow", chromedp.EmulateViewport(700, 800), chromedp.Navigate(base+"/today/"), top("Inbox,Brief,Sprint,Team"),
		chromedp.Evaluate(`document.querySelector('.page-links').style.maxWidth='160px'`, nil), top("Inbox,Brief"),
		wait(`document.querySelector('.page-more').getBoundingClientRect().right<=document.querySelector('.page-links').getBoundingClientRect().right+1`),
		chromedp.Evaluate(`document.querySelector('.page-links').style.maxWidth='60px'`, nil), top("Inbox"),
		wait(`(n=>n.lastElementChild.getBoundingClientRect().right<=n.getBoundingClientRect().right+1)(document.querySelector('.page-links'))`),
		chromedp.Evaluate(`document.querySelector('.page-links').style.maxWidth=''`, nil), top("Inbox,Brief,Sprint,Team"))
	// Chosen from "…", an app that may be beside the chat opens there.
	run("from the list", chromedp.EmulateViewport(1200, 800), wait(`!document.querySelector('.tc-layout.tc-stack')`),
		open, chromedp.Click(`.page-row a[data-app="team"]`, chromedp.ByQuery),
		wait(`location.pathname==='/today/'&&document.querySelector('#today-app-frame')?.contentDocument?.location.pathname==='/team/'&&!document.querySelector('.page-more').open`),
		open, star("inbox"), top("Brief,Sprint,Team"), wait(`document.querySelector('.page-links > a[aria-current]').textContent==='Team'`))
	// Another one opens as its own page, and is recent afterwards.
	run("own page", chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := chromedp.RunResponse(ctx, chromedp.Click(`.page-row a[data-app="mb"]`, chromedp.ByQuery))
		return err
	}), wait(`location.pathname==='/mb/'`))
	run("phone width", chromedp.EmulateViewport(390, 844), chromedp.Navigate(base+"/team/"),
		wait(`(n=>n.children.length>1&&n.firstElementChild.textContent==='Brief'&&n.getBoundingClientRect().top>=document.querySelector('#brand').getBoundingClientRect().bottom-1&&['#chat-btn','#look-menu','#all-apps-btn'].every(i=>!document.querySelector(i)||document.querySelector(i).getBoundingClientRect().top<document.querySelector('#brand').getBoundingClientRect().bottom))(document.querySelector('.page-links'))`), open,
		wait(`document.querySelector('.page-menu h2').textContent==='Recent'&&document.querySelector('.page-row a').textContent==='Messages'`),
		wait(`(r=>r.left>=0&&r.right<=innerWidth&&r.width>150)(document.querySelector('.page-menu').getBoundingClientRect())&&document.documentElement.scrollWidth<=innerWidth`))
	shot("links-phone")
	// "…" at the far right: the list and its stars stay in the window.
	run("crowded", chromedp.EmulateViewport(640, 800), chromedp.Navigate(base+"/team/"),
		chromedp.Evaluate(`document.querySelector('.page-more').style.marginLeft='auto'`, nil), open,
		wait(`(()=>{const m=document.querySelector('.page-more').getBoundingClientRect(),r=document.querySelector('.page-menu').getBoundingClientRect(),b=document.querySelector('.page-row button').getBoundingClientRect();return innerWidth-m.left<240&&r.left>=0&&r.right<=innerWidth&&b.right<=innerWidth})()`))
	run("star while open", chromedp.EmulateViewport(390, 844), chromedp.Navigate(base+"/team/"),
		chromedp.Evaluate(`document.querySelector('.page-menu a[data-app="mb"]').textContent='A longer name'`, nil), open, star("mb"),
		wait(`(r=>document.querySelector('.page-links > a').textContent==='A longer name'&&r.left>=0&&r.right<=innerWidth)(document.querySelector('.page-menu').getBoundingClientRect())`), star("mb"), chromedp.KeyEvent("\x1b"))
	// One long name, also after the hint to install Today, leaves "…" in reach.
	run("long name", chromedp.EmulateViewport(700, 800), chromedp.Navigate(base+"/team/"),
		chromedp.Evaluate(`(()=>{const n=document.querySelector('.page-links');n.insertAdjacentHTML('afterbegin','<span class="hint">To use Today, install it.</span>');for(const a of n.querySelectorAll('a'))a.textContent='A very long name for an app that is starred';n.style.maxWidth='230px'})()`, nil),
		wait(`(n=>n.querySelectorAll(':scope > a').length===1&&n.querySelector(':scope > a').offsetWidth>30&&n.lastElementChild.getBoundingClientRect().right<=n.getBoundingClientRect().right+1)(document.querySelector('.page-links'))`))
	assertNoJSErrors(t, "page links", errs())
}

// A star set in one tab survives a click in an Apps page opened before it.
func TestAppsPageKeepsStarFromAnotherTab(t *testing.T) {
	base, ctx, _ := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "inbox", Label: "Inbox", Path: "/inbox/", Available: true, Mode: atlas.WebInProcess},
		{Name: "mb", Label: "Messages", Path: "/mb/", Available: true, Mode: atlas.WebInProcess},
	}}, nil)
	var got string
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(`.tile[data-app=mb]`, chromedp.ByQuery),
		// Another document of this address writes, as another tab would.
		chromedp.Evaluate(`(()=>{const f=document.createElement('iframe');f.src='/inbox/';document.body.append(f);return new Promise(r=>{f.onload=()=>{f.contentWindow.localStorage.setItem('bashy.apps.config','{"v":2,"favorites":["inbox"]}');setTimeout(()=>r(1),300)}})})()`, nil, func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }),
		chromedp.Evaluate(`recordVisit('mb');localStorage.getItem('bashy.apps.config')`, &got)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `"favorites":["inbox"]`) || !strings.Contains(got, `"recents":["mb"]`) {
		t.Fatalf("settings after the click: %s", got)
	}
}
