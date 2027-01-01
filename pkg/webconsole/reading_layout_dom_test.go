//go:build verifydom

package webconsole

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

func TestDOMReadingPagesPhoneLayout(t *testing.T) {
	stubBoard(t)
	feed := newFakeTodayFeed(t, "<p>Sample brief</p>")
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Brief", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "sprint", Label: "Sprint", Path: "/sprint/", Mode: atlas.WebInProcess, Available: true},
		{Name: "team", Label: "Team", Path: "/team/", Mode: atlas.WebInProcess, Available: true},
	}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/team" {
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "members": []any{}, "chain": []any{}})
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	if err := chromedp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"today", "sprint", "team"} {
		useChat(t, ctx, chromedp.Navigate(base+"/"+path+"/"), chromedp.WaitReady("#wordmark", chromedp.ByQuery))
		if path == "sprint" {
			useChat(t, ctx, chromedp.WaitReady(".new-sprint-link", chromedp.ByQuery))
		}
		for _, width := range []int64{1440, 600, 390} {
			for _, theme := range []string{"light", "dark"} {
				useChat(t, ctx, chromedp.EmulateViewport(width, 844), chromedp.Evaluate(`document.documentElement.dataset.theme='`+theme+`'`, nil))
				var wrong []string
				useChat(t, ctx, chromedp.Evaluate(`(()=>{
					const bad=[],body=document.body,main=document.querySelector('main');
					if(document.querySelector('#wordmark').textContent.trim()!=='Bashy')bad.push('wordmark');
					if(document.documentElement.scrollWidth>innerWidth+1)bad.push('horizontal overflow');
					if(innerWidth<=600){
						if(getComputedStyle(body).overflowY!=='visible')bad.push('body creates its own vertical scroller');
						if(main.id==='bd-page'&&getComputedStyle(main).overflowY!=='visible')bad.push('nested Sprint scroller');
					}
					const a=document.querySelector('.new-sprint-link span');
					if(a){
						const range=document.createRange();range.selectNodeContents(a);if(range.getClientRects().length!==1)bad.push('New sprint wraps');
						const box=a.parentElement.getBoundingClientRect(),text=range.getBoundingClientRect(),icon=a.parentElement.querySelector('svg').getBoundingClientRect();
						if(text.left<box.left||text.right>box.right||icon.width<12||icon.left<box.left)bad.push('New sprint content escapes link or icon shrinks');
						for(const sibling of a.parentElement.parentElement.children){if(sibling===a.parentElement)continue;const r=sibling.getBoundingClientRect();if(r.width&&r.height&&Math.min(r.right,box.right)-Math.max(r.left,box.left)>1&&Math.min(r.bottom,box.bottom)-Math.max(r.top,box.top)>1)bad.push('New sprint overlaps sibling');}
					}
					return bad;
				})()`, &wrong))
				if len(wrong) > 0 {
					t.Fatalf("%s %d %s: %v", path, width, theme, wrong)
				}
				if dir := os.Getenv("BASHY_TEST_SHOTS"); dir != "" && width != 600 {
					var buf []byte
					useChat(t, ctx, chromedp.CaptureScreenshot(&buf))
					if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d-%s.png", path, width, theme)), buf, 0600); err != nil {
						t.Fatal(err)
					}
					if path == "sprint" {
						useChat(t, ctx, chromedp.ScrollIntoView(".new-sprint-link", chromedp.ByQuery), chromedp.CaptureScreenshot(&buf))
						if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("sprint-action-%d-%s.png", width, theme)), buf, 0600); err != nil {
							t.Fatal(err)
						}
						useChat(t, ctx, chromedp.Evaluate(`window.scrollTo(0,0);document.querySelector('#bd-page').scrollTop=0`, nil))
					}
				}
			}
		}
		// A long page moves the document, not a second body viewport.
		useChat(t, ctx, chromedp.EmulateViewport(390, 844), chromedp.Evaluate(`(()=>{const p=document.createElement('div');p.style.height='1800px';p.textContent='Synthetic long-page fixture';document.querySelector('main').append(p);window.scrollTo(0,200);})()`, nil), chromedp.Poll(`window.scrollY>0 && document.body.scrollTop===0`, nil))
	}
	assertNoJSErrors(t, "reading pages", errs())
}
