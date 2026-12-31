//go:build verifydom

package webconsole

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// The person sorts both member lists by vendor, band, time worked, or sprint
// and story. The choice is remembered and holds when the list refreshes.
func TestTeamSort(t *testing.T) {
	ago := func(d time.Duration) string { return time.Now().Add(-d).Format(time.RFC3339) }
	data := fmt.Sprintf(`{"chain":[{"role":"conductor:27","kind":"manager","member":"moss","name":"Moss","sprint":27,"sprint_title":"Plan the garden","running":true}],
 "members":[
 {"name":"lark","nick":"Lark","agent_key":"lark","app":"Codex","band":3,"working":true,"state":"waiting_owner","sprint":27,"todo":"12","task":"Choose a date","since":%q},
 {"name":"moss","nick":"Moss","agent_key":"moss","app":"Claude","band":5,"working":true,"state":"working","sprint":27,"task":"Plan the garden","since":%q},
 {"name":"reed","nick":"Reed","agent_key":"reed","app":"Codex","band":4,"working":true,"state":"working","sprint":31,"todo":"40","task":"Check the seeds","since":%q},
 {"name":"wren","nick":"Wren","agent_key":"wren","app":"Claude","band":4,"working":true,"state":"working","sprint":27,"todo":"9","task":"Water the beds"},
 {"name":"fern","nick":"Fern","agent_key":"fern","state":"free"}]}`, ago(5*time.Minute), ago(51*time.Hour+time.Minute), ago(3*time.Hour+20*time.Minute))
	var phone atomic.Bool
	var stopped atomic.Value
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/team":
				if phone.Load() {
					io.WriteString(w, regexp.MustCompile(`"(todo|task)":"[^"]*",`).ReplaceAllString(data[:len(data)-1], "")+`,"read_only":true}`)
					return
				}
				io.WriteString(w, data)
				return
			case "/api/team/stop":
				b, _ := io.ReadAll(r.Body)
				stopped.Store(string(b))
				io.WriteString(w, `{"ok":true}`)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	const read = `(() => { const out = [];
 for (const e of document.querySelectorAll(%q)) {
  if (e.matches('h3')) out.push('[' + e.firstChild.textContent + ' ' + e.lastChild.textContent + ']');
  else out.push(e.querySelector('strong,.tm-name').firstChild.textContent);
 } return out.join(' '); })()`
	work, members := fmt.Sprintf(read, "#team-work-rows h3, #team-work-rows .tm-work[data-state]"), fmt.Sprintf(read, "#team-list h3, #team-list .tm-card")
	want := map[string]string{
		"vendor": "[Claude 2] Moss Wren [Codex 2] Lark Reed [Vendor unknown 1] Fern",
		"band":   "[Band 5 1] Moss [Band 4 2] Reed Wren [Band 3 1] Lark [No band 1] Fern",
		"time":   "Moss Reed Lark Wren Fern",
		"sprint": "[Sprint #31 1] Reed [Sprint #27: Plan the garden 3] Wren Lark Moss [No sprint 1] Fern",
		"":       "Lark Moss Reed Wren Fern",
	}
	for _, width := range []int64{1280, 390} {
		for _, by := range []string{"vendor", "band", "time", "sprint", ""} {
			var inWork, inMembers, moss, kept string
			var chainHides, overflow bool
			pick := fmt.Sprintf(`(() => { const s = document.querySelector('#team-sort-by'); s.value = %q; s.dispatchEvent(new Event('change')); return true; })()`, by)
			shot := func(view string) chromedp.Action {
				var buf []byte
				return chromedp.Tasks{chromedp.FullScreenshot(&buf, 100), chromedp.ActionFunc(func(_ context.Context) error {
					dir := os.Getenv("BASHY_TEST_SHOTS")
					if dir == "" {
						return nil
					}
					return os.WriteFile(filepath.Join(dir, fmt.Sprintf("team-sort-%s-%s-%d.png", view, by, width)), buf, 0o644)
				})}
			}
			if err := chromedp.Run(ctx, chromedp.EmulateViewport(width, 1000), chromedp.Navigate(base+"/team/"),
				chromedp.Click(`[data-view="work"]`, chromedp.ByQuery), chromedp.WaitVisible("#team-sort-by", chromedp.ByQuery),
				chromedp.Evaluate(pick, nil),
				chromedp.Evaluate(work, &inWork), chromedp.Evaluate(members, &inMembers),
				chromedp.Evaluate(`[...document.querySelectorAll('#team-work-rows .tm-work')].find(e => e.innerText.includes('Moss')).innerText`, &moss),
				chromedp.Evaluate(`document.documentElement.scrollWidth > innerWidth`, &overflow), shot("work"),
				chromedp.Click(`[data-view="members"]`, chromedp.ByQuery), shot("members"),
				chromedp.Click(`[data-view="chain"]`, chromedp.ByQuery),
				chromedp.Evaluate(`!document.querySelector('#team-sort').offsetWidth`, &chainHides),
				chromedp.Reload(), chromedp.WaitVisible("#team-work-rows .tm-work[data-state]", chromedp.ByQuery),
				chromedp.Evaluate(`document.querySelector('#team-sort-by').value + '|' + `+work, &kept)); err != nil {
				t.Fatal(err)
			}
			if inWork != want[by] || inMembers != want[by] {
				t.Errorf("sort %q at %d:\n assignments %s\n members     %s\n want        %s", by, width, inWork, inMembers, want[by])
			}
			if kept != by+"|"+want[by] {
				t.Errorf("sort %q after a reload: %s", by, kept)
			}
			if !strings.Contains(moss, "2 d 3 h so far") || !chainHides || overflow {
				t.Errorf("sort %q at %d: row %q, sort hidden for the tree %t, overflow %t", by, width, moss, chainHides, overflow)
			}
		}
	}
	// An open question outlives another order, acts on its member, and the
	// list read after it keeps the order.
	var question, after string
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 1000), chromedp.Navigate(base+"/team/"),
		chromedp.Click(`[data-view="members"]`, chromedp.ByQuery), chromedp.Click(`.tm-card[data-member="moss"] .tm-btn`, chromedp.ByQuery),
		chromedp.WaitVisible("#team-confirm", chromedp.ByQuery),
		chromedp.Evaluate(`(() => { const s = document.querySelector('#team-sort-by'); s.value = 'band'; s.dispatchEvent(new Event('change')); return document.querySelector('#team-confirm').hidden ? 'closed' : document.querySelector('#team-confirm-text').textContent; })()`, &question),
		chromedp.Evaluate(`document.querySelector('#team-list').replaceChildren()`, nil),
		chromedp.Click("#team-confirm-yes", chromedp.ByQuery), chromedp.WaitReady("#team-list .tm-card", chromedp.ByQuery),
		chromedp.Evaluate(members, &after)); err != nil {
		t.Fatal(err)
	}
	if got, _ := stopped.Load().(string); question != "Stop Moss on Sprint 27?" || !strings.Contains(got, `"name":"moss"`) || after != want["band"] {
		t.Errorf("question %q, stopped %s, then %s", question, got, after)
	}
	// A phone that only reads gets no story and no task.
	phone.Store(true)
	var onPhone string
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(390, 1000), chromedp.Navigate(base+"/team/"),
		chromedp.WaitReady("#team-list .tm-card", chromedp.ByQuery),
		chromedp.Evaluate(`(() => { const s = document.querySelector('#team-sort-by'); s.value = 'sprint'; s.dispatchEvent(new Event('change')); return true; })()`, nil),
		chromedp.Evaluate(members, &onPhone)); err != nil {
		t.Fatal(err)
	}
	if wantPhone := "[Sprint #31 1] Reed [Sprint #27: Plan the garden 3] Lark Moss Wren [No sprint 1] Fern"; onPhone != wantPhone {
		t.Errorf("phone: %s\nwant   %s", onPhone, wantPhone)
	}
	assertNoJSErrors(t, "team sort", errs())
}
