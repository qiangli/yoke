//go:build verifydom

package webconsole

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/fleet"
)

func phoneBrowser(t *testing.T) (*phoneFixture, func(...chromedp.Action)) {
	t.Helper()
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
	t.Cleanup(done)
	ctx, cancel := chromedp.NewContext(alloc)
	t.Cleanup(cancel)
	ctx, stop := context.WithTimeout(ctx, 30*time.Second)
	t.Cleanup(stop)
	run := func(steps ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, steps...); err != nil {
			t.Fatal(err)
		}
	}
	return f, run
}

func phoneClick(sel string) chromedp.Action { return chromedp.Click(sel, chromedp.ByQuery) }
func navigatePhone(sel string) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error { _, err := chromedp.RunResponse(ctx, phoneClick(sel)); return err })
}

func TestPhoneBrowser(t *testing.T) {
	f, run := phoneBrowser(t)
	click := phoneClick
	run(chromedp.Navigate(f.local.URL+"/today/"), click("#today-phone"), chromedp.Poll(`!!document.querySelector('#phone-login')`, nil))
	run(navigatePhone("#phone-login"), chromedp.SendKeys("#login-password", "fixture", chromedp.ByQuery), navigatePhone("button[type=submit]"))
	run(chromedp.WaitVisible("dialog[open] #phone-allow", chromedp.ByQuery))
	f.check(false)

	var raw string
	run(chromedp.Evaluate(`(()=>{const send=window.fetch;window.fetch=async(...args)=>{const r=await send(...args);if(r.url.endsWith("/api/pair"))window.scan=(await r.clone().json()).addresses[1].url;return r}})()`, nil), click("#phone-allow"), chromedp.WaitVisible(".pair-qr", chromedp.ByQuery), chromedp.Evaluate("window.scan", &raw))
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

func TestPhoneOneClick(t *testing.T) {
	for _, tc := range []struct {
		page, button string
		w, h         int64
	}{{"/today/", "#today-phone", 1400, 820}, {"/today/", "#today-phone", 390, 844}, {"/", "#settings-btn", 1400, 820}, {"/", "#settings-btn", 390, 844}} {
		t.Run(tc.button+strconv.Itoa(int(tc.w)), func(t *testing.T) {
			f, run := phoneBrowser(t)
			run(chromedp.EmulateViewport(tc.w, tc.h), network.SetCookie(sessionCookie, f.owner.Value).WithURL(f.local.URL+"/"), chromedp.Navigate(f.local.URL+tc.page), phoneClick(tc.button), chromedp.WaitVisible("#phone-allow", chromedp.ByQuery))
			var off bool
			run(chromedp.Evaluate(`document.getElementById("phone-allow").innerText==="Allow and show the code" && !document.querySelector("#pair-section details[open],.pair-qr") && !document.getElementById("pair-btn").offsetHeight && !document.getElementById("pair-refresh").offsetHeight && document.getElementById("phone-allow").getBoundingClientRect().bottom<=innerHeight`, &off))
			if !off {
				t.Fatal("one-click action missing or outside viewport")
			}
			run(chromedp.DoubleClick("#phone-allow", chromedp.ByQuery), chromedp.WaitVisible(".pair-qr", chromedp.ByQuery), chromedp.Evaluate(`document.querySelector('#phone-off').click()`, nil))
			var inView bool
			run(chromedp.Evaluate(`(()=>{const img=document.querySelector(".pair-qr"),r=img.getBoundingClientRect();window.firstCode=img.src;return r.width>=220 && r.top>=0&&r.left>=0&&r.right<=innerWidth&&r.bottom<=innerHeight&&document.querySelectorAll('.pair-qr').length===1&&document.querySelector('#phone-off').getBoundingClientRect().bottom<=innerHeight})()`, &inView))
			if !inView {
				t.Fatal("code or controls outside viewport")
			}
			run(phoneClick("#phone-alternate"), chromedp.Poll(`document.querySelector(".pair-qr").src!==window.firstCode`, nil))
			f.check(true)
			if len(f.s.pairing.mustLoad(t).Tickets) != 1 {
				t.Fatal("unexpected ticket count")
			}
		})
	}
}

func TestPhoneCodeChanges(t *testing.T) {
	for _, kind := range []string{"choices", "expired", "scan", "scan before replacement", "reopen"} {
		t.Run(kind, func(t *testing.T) {
			f, run := phoneBrowser(t)
			run(network.SetCookie(sessionCookie, f.owner.Value).WithURL(f.local.URL+"/"), chromedp.Navigate(f.local.URL+"/today/"), phoneClick("#today-phone"), chromedp.WaitVisible("#phone-allow", chromedp.ByQuery))
			// Observe the actual mint response as the scanner would see it.
			run(chromedp.Evaluate(`(()=>{
 const send=window.fetch;
 window.codes=[];
 window.fetch=async(...args)=>{
 const r=await send(...args);
 if(r.url.endsWith("/api/pair"))window.codes.push(await r.clone().json());
 return r;
 };
 })()`, nil), phoneClick("#phone-allow"), chromedp.WaitVisible(".pair-qr", chromedp.ByQuery))
			checkCount := func(count int) {
				t.Helper()
				run(chromedp.Poll(`window.codes.length===`+strconv.Itoa(count)+` && document.querySelector(".pair-qr")?.src===window.codes.at(-1).addresses[0].qr`, nil))
			}
			checkCount(1)
			switch kind {
			case "choices":
				run(phoneClick("#phone-choices summary"), phoneClick(".pair-scope-box[value=meet]"))
				checkCount(2)
				run(chromedp.Evaluate(`(()=>{const choice=document.querySelector("#pair-ttl");choice.value="4";choice.dispatchEvent(new Event("change",{bubbles:true}))})()`, nil))
				checkCount(3)
				st := f.s.pairing.mustLoad(t)
				if len(st.Tickets) != 3 || st.openTickets(time.Now()) != 1 || st.Tickets[2].TTL != "4h0m0s" || slices.Contains(st.Tickets[2].Scope, "meet") || !st.Tickets[2].open(time.Now()) {
					t.Fatal("active choices do not match newest code")
				}
			case "expired":
				run(chromedp.Evaluate(`(()=>{const now=Date.now();Date.now=()=>now+125000})()`, nil), chromedp.WaitVisible("#pair-refresh", chromedp.ByQuery))
				var expired bool
				run(chromedp.Evaluate(`!document.querySelector('.pair-qr')&&document.querySelector('#pair-refresh').textContent==='New code'`, &expired))
				if !expired {
					t.Fatal("expired code remained visible")
				}
				run(chromedp.Evaluate(`Date.now=()=>performance.timeOrigin+performance.now()`, nil), phoneClick("#pair-refresh"))
				checkCount(2)
			case "reopen":
				run(chromedp.Evaluate(`document.querySelector('#settings').close()`, nil), chromedp.WaitNotPresent(".pair-qr", chromedp.ByQuery), phoneClick("#today-phone"))
				checkCount(2)
			case "scan", "scan before replacement":
				var secret string
				run(chromedp.Evaluate(`new URL(window.codes[0].addresses[1].url).hash.slice(1)`, &secret))
				if kind == "scan before replacement" {
					// Hold the request until the old code has been scanned.
					run(chromedp.Evaluate(`(()=>{const send=window.fetch;window.fetch=(...args)=>String(args[0]).endsWith('/api/pair')?new Promise(resolve=>window.release=()=>{window.fetch=send;resolve(send(...args))}):send(...args)})()`, nil), phoneClick("#phone-choices summary"), phoneClick(".pair-scope-box[value=meet]"), chromedp.Poll("!!window.release", nil))
				}
				if _, err := f.s.pairing.redeem(secret, "Test phone", "browser"); err != nil {
					t.Fatal(err)
				}
				if kind == "scan before replacement" {
					run(chromedp.Evaluate("window.release()", nil))
				}
				run(chromedp.Poll(`document.body.innerText.includes("Test phone is connected")&&!document.querySelector('.pair-qr')&&!!document.querySelector('#phone-add')`, nil))
				var before int
				run(chromedp.Evaluate("window.codes.length", &before), phoneClick("#phone-add"))
				checkCount(before + 1)
			}
		})
	}
}
