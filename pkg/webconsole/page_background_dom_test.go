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
		{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Mode: atlas.WebInProcess},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Mode: atlas.WebInProcess},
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
				if chromedp.Run(ctx, emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: scheme}}), chromedp.Sleep(600*time.Millisecond), chromedp.CaptureScreenshot(&buf)) == nil {
					_ = os.WriteFile(filepath.Join(dir, "bg-"+strings.Trim(page, "/")+"-"+scheme+".png"), buf, 0o644)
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
	// The footer of a short page is at the bottom, not in the picture.
	var low bool
	run("footer", chromedp.Evaluate(`document.querySelector('#app-foot').getBoundingClientRect().bottom>=innerHeight-2`, &low))
	if !low {
		t.Error("the footer stands in the middle of the background")
	}
	var inside bool
	run("beside", chromedp.Navigate(base+"/today/"), chromedp.Click(`#today-nav a[href="team/"]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('#today-app-frame')?.contentDocument?.readyState==='complete'&&!!document.querySelector('#today-app-frame').contentDocument.querySelector('#team-page')`, nil),
		chromedp.Evaluate(`!!document.querySelector('#today-app-frame').contentDocument.querySelector('#bg')`, &inside))
	if inside {
		t.Error("the page beside the chat paints a background of its own")
	}
	run("none", chromedp.Evaluate(`localStorage.setItem('bashy.apps.config','{"v":2,"background":"none"}')`, nil))
	look("/team/", "none,false,false,true")
	assertNoJSErrors(t, "background", errs())
}
