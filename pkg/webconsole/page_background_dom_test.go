// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

// The background chosen on the Apps page is behind Today, Sprint and Team, and
// not a second time inside a page held beside the chat.
func TestContentPagesUseAppsBackground(t *testing.T) {
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess},
	}}, nil)
	const probe = `(()=>{const b=document.querySelector('#bg');return [b.dataset.bashyBg,document.body.classList.contains('has-bg'),getComputedStyle(b).backgroundImage!=='none',b.getBoundingClientRect().height>=innerHeight-1].join()})()`
	run := func(what string, a ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, a...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	look := func(page, want string) {
		t.Helper()
		var got string
		run(page, chromedp.Navigate(base+page), chromedp.Evaluate(probe, &got))
		if got != want {
			t.Errorf("%s background = %s, want %s", page, got, want)
		}
		if dir := os.Getenv("BASHY_TEST_SHOTS"); dir != "" && !strings.HasPrefix(want, "none") {
			for _, scheme := range []string{"light", "dark"} {
				var buf []byte
				if chromedp.Run(ctx, emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}}), chromedp.Reload(), chromedp.Sleep(600*time.Millisecond), chromedp.CaptureScreenshot(&buf)) == nil {
					_ = os.WriteFile(filepath.Join(dir, "bg-"+strings.Trim(page+"apps", "/")[:4]+"-"+scheme+".png"), buf, 0o644)
				}
			}
		}
	}
	run("size", chromedp.EmulateViewport(1600, 900))
	look("/today/", "sky,true,true,true")
	run("choose", chromedp.Evaluate(`localStorage.setItem('bashy.apps.config','{"v":2,"background":"mountains"}')`, nil))
	for _, page := range []string{"/today/", "/sprint/", "/team/"} {
		look(page, "mountains,true,true,true")
	}
	// Apps is a page like the others: the same header, without the app links,
	// because its content is the list of all apps.
	const head = `(()=>{const r=s=>{const b=document.querySelector(s).getBoundingClientRect();return [b.x,b.y,b.width,b.height].map(Math.round)};return [r('#bar'),r('#brand > :first-child')].join()})()`
	var apps string
	var none bool
	look("/", "mountains,true,true,true")
	run("apps header", chromedp.Evaluate(head, &apps), chromedp.Evaluate(`!document.querySelector('.page-links')&&!!document.querySelector('#settings-btn')`, &none))
	if !none {
		t.Error("Apps shows the app links in its header, or has no Settings")
	}
	for _, page := range []string{"/today/", "/sprint/", "/team/"} {
		var got, home string
		run(page, chromedp.Navigate(base+page), chromedp.Evaluate(head, &got), chromedp.Evaluate(`document.querySelector('#all-apps-btn')?.pathname||''`, &home))
		if got != apps {
			t.Errorf("%s header = %s, Apps has %s", page, got, apps)
		}
		if home != "/" {
			t.Errorf("%s: the way back to Apps = %q", page, home)
		}
	}
	// The footer of a short page is at the bottom, not in the picture.
	var low bool
	run("footer", chromedp.Evaluate(`document.querySelector('#app-foot').getBoundingClientRect().bottom>=innerHeight-2`, &low))
	if !low {
		t.Error("the footer stands in the middle of the background")
	}
	var inside bool
	run("beside", chromedp.Navigate(base+"/today/"), chromedp.Click(`#today-nav a[href="team/"]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('#today-app-frame')?.contentDocument?.readyState==='complete'&&!!document.querySelector('#today-app-frame').contentDocument.querySelector('#team-page')`, nil),
		chromedp.Evaluate(`!!document.querySelector('#today-app-frame').contentDocument.querySelector('#bg,#top-strip')`, &inside))
	if inside {
		t.Error("the page beside the chat has a background or a top bar of its own")
	}
	run("none", chromedp.Evaluate(`localStorage.setItem('bashy.apps.config','{"v":2,"background":"none"}')`, nil))
	look("/team/", "none,false,false,true")
	assertNoJSErrors(t, "background", errs())
}
