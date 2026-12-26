//go:build verifydom

package webconsole

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/fleet"
)

func TestPhoneBrowser(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	site := t.TempDir()
	t.Setenv("BASHY_APPS_DIR", t.TempDir())
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("<!doctype html><title>Today</title>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := fleet.New(fleet.WithAppValidate(ValidateRegisteredApp)).SaveApp(fleet.App{Name: "today", Label: "Today", Type: fleet.AppTypeSite, Source: site}); err != nil {
		t.Fatal(err)
	}
	f := phoneTest(t)
	f.s.auth = okAuth{"fixture"}
	alloc, done := chromedp.NewExecAllocator(context.Background(), browserOpts()...)
	defer done()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, 18*time.Second)
	defer stop()
	run := func(steps ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, steps...); err != nil {
			t.Fatal(err)
		}
	}
	click := func(sel string) chromedp.Action { return chromedp.Click(sel, chromedp.ByQuery) }
	run(chromedp.Navigate(f.local.URL+"/today/"), click("#today-phone"), chromedp.Poll(`!!document.querySelector('#phone-login')`, nil))
	if _, err := chromedp.RunResponse(ctx, click("#phone-login")); err != nil {
		t.Fatal(err)
	}
	if _, err := chromedp.RunResponse(ctx, chromedp.SendKeys("#login-password", "fixture", chromedp.ByQuery), click("button[type=submit]")); err != nil {
		t.Fatal(err)
	}
	run(chromedp.WaitVisible("dialog[open] #phone-allow", chromedp.ByQuery))
	f.check(false)
	run(click("#phone-allow"), chromedp.Poll(`!!document.querySelector('#phone-off')`, nil))
	f.check(false)
	var raw string
	run(chromedp.Evaluate(`(()=>{const send=window.fetch;window.fetch=async(...args)=>{const r=await send(...args);if(r.url.endsWith("/api/pair"))window.scan=(await r.clone().json()).addresses[1].url;return r}})()`, nil), click("#pair-btn"), chromedp.WaitVisible(".pair-qr", chromedp.ByQuery), chromedp.Evaluate("window.scan", &raw))
	u, err := url.Parse(raw)
	if err != nil || u.Fragment == "" {
		t.Fatal("missing pass")
	}
	// A real browser follows the fragment bootstrap, single-use POST and
	// landing redirect. No ticket can remain in the current or back history.
	run(chromedp.Navigate(raw))
	run(chromedp.WaitVisible("body", chromedp.ByQuery), chromedp.WaitReady("script[src*='today_chat']", chromedp.ByQuery), chromedp.Poll(`location.pathname==='/today/'&&!location.hash&&!location.search&&!document.querySelector('#today-phone,#pair-btn')`, nil))
	run(chromedp.ActionFunc(func(ctx context.Context) error {
		_, entries, err := page.GetNavigationHistory().Do(ctx)
		for _, entry := range entries {
			if strings.Contains(entry.URL, u.Fragment) || strings.Contains(entry.UserTypedURL, u.Fragment) {
				t.Fatal("ticket in history")
			}
		}
		return err
	}))
	f.post("/api/phone", `{"enabled":false}`, 200)
	f.check(false)
}
