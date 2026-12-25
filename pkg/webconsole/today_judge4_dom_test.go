//go:build verifydom

package webconsole

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

// The person never sees the staged page's own loading state: from the change
// to the end the shown frame is never lower than before, and the place the
// person scrolled to stays. Driven by the stream itself, tab visible.
func TestJudge4ViewThenData(t *testing.T) {
	oldTick, oldAge := todayStreamTick, todayRecordMaxAge
	todayStreamTick, todayRecordMaxAge = 50*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { todayStreamTick, todayRecordMaxAge = oldTick, oldAge })
	feed := newFakeTodayFeed(t, `<!doctype html><html><body><div id="x">loading</div><script>
((f)=>f())(()=>fetch('./view.json').then(r=>r.json()).then(()=>new Promise(r=>setTimeout(r,200))).then(()=>fetch('./data.json')).then(r=>r.json()).then(d=>{ document.getElementById('x').innerHTML = d.sections[0].items.map(i=>'<p style="height:300px">'+i.title+'</p>').join(''); }));
</script></body></html>`)
	mk := func(items string) string {
		return `{"schema":"dhnt.today/v1","stats":"1","sections":[{"id":"work","title":"Work","items":[` + items + `]}]}`
	}
	six := `{"id":"a","title":"A"},{"id":"b","title":"B"},{"id":"c","title":"C"},{"id":"d","title":"D"},{"id":"e","title":"E"},{"id":"f","title":"F"}`
	feed.record = mk(six)
	base, ctx, _ := domEnv(t, Options{Panels: []Panel{{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true}}})
	var h0, minH, y0, minY, h1 float64
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/today/"), chromedp.Sleep(2500*time.Millisecond),
		chromedp.Evaluate(`window.scrollTo(0,1200); window.__f0=document.querySelector('#today-feed-frame'); window.__minH=1e9; window.__minY=1e9;
(function tick(){const f=document.querySelector('#today-feed-frame'); window.__minH=Math.min(window.__minH,f?f.offsetHeight:0); window.__minY=Math.min(window.__minY,window.scrollY); requestAnimationFrame(tick)})(); window.__f0.offsetHeight`, &h0),
		chromedp.Evaluate(`window.scrollY`, &y0)); err != nil {
		t.Fatal(err)
	}
	feed.mu.Lock()
	feed.record = mk(six + `,{"id":"g","title":"G"}`)
	feed.mu.Unlock()
	var took bool
	if err := chromedp.Run(ctx, chromedp.Sleep(3*time.Second),
		chromedp.Evaluate(`document.querySelector('#today-feed-frame')!==window.__f0`, &took),
		chromedp.Evaluate(`window.__minH`, &minH), chromedp.Evaluate(`window.__minY`, &minY),
		chromedp.Evaluate(`document.querySelector('#today-feed-frame').offsetHeight`, &h1)); err != nil {
		t.Fatal(err)
	}
	t.Logf("height before=%v lowest=%v after=%v; scroll before=%v lowest=%v; tookOver=%v", h0, minH, h1, y0, minY, took)
	if !took || minH < h0 || minY < y0 {
		t.Fatal("the page jumped while the new content was loading")
	}
}
