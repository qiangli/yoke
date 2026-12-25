//go:build verifydom

package webconsole

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

// A page that sends no size of its own: the core script inside the frame
// measures it, as it does for the shipped page.
func TestJudgeStagedRealPageTakesOver(t *testing.T) {
	feed := newFakeTodayFeed(t, `<!doctype html><html><body><div id="x">loading</div><script>
fetch('./data.json').then(r=>r.json()).then(d=>{ document.getElementById('x').innerHTML = d.sections[0].items.map(i=>'<p style="height:300px">'+i.title+'</p>').join(''); });
</script></body></html>`)
	mk := func(items string) string {
		return `{"schema":"dhnt.today/v1","stats":"1","sections":[{"id":"work","title":"Work","items":[` + items + `]}]}`
	}
	feed.record = mk(`{"id":"a","title":"A"},{"id":"b","title":"B"},{"id":"c","title":"C"}`)
	base, ctx, _ := domEnv(t, Options{Panels: []Panel{{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true}}})
	var h0, h1, hEarly string
	var took bool
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/today/"), chromedp.Sleep(3*time.Second),
		chromedp.Evaluate(`window.__f0=document.querySelector('#today-feed-frame'); window.__f0.style.height`, &h0)); err != nil {
		t.Fatal(err)
	}
	feed.mu.Lock()
	feed.record = mk(`{"id":"a","title":"A"},{"id":"b","title":"B"},{"id":"c","title":"C2"},{"id":"d","title":"D"}`)
	feed.mu.Unlock()
	if err := chromedp.Run(ctx, chromedp.Evaluate(`window.__early='';new MutationObserver(()=>{const f=document.querySelector('#today-feed-frame'); if(f&&f!==window.__f0&&!window.__early) window.__early='h='+f.offsetHeight;}).observe(document.body,{childList:true,subtree:true,attributes:true}); window.todayRefresh()`, nil),
		chromedp.Sleep(7*time.Second),
		chromedp.Evaluate(`document.querySelector('#today-feed-frame')!==window.__f0`, &took),
		chromedp.Evaluate(`window.__early`, &hEarly),
		chromedp.Evaluate(`document.querySelector('#today-feed-frame').style.height`, &h1)); err != nil {
		t.Fatal(err)
	}
	t.Logf("before=%s tookOver=%v firstShown=%s after=%s", h0, took, hEarly, h1)
	if !took {
		t.Fatal("changed record never shown: staged frame did not take over")
	}
}
