// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// The browser's clock starts at Wednesday 2027-03-10 23:30 in the zone the
// tests set (Asia/Kolkata, UTC+5:30), whatever the computer says.
const chatTimeClock = `(()=>{const R=Date,off=R.parse('2027-03-10T18:00:00Z')-R.now();window.__shift=0;
class D extends R{constructor(...a){a.length?super(...a):super(R.now()+off+window.__shift)}static now(){return R.now()+off+window.__shift}}
window.Date=D})()`

type chatTimeFake struct {
	sync.Mutex
	messages []map[string]string
	posts    []string
	hold     chan struct{}
}

func (f *chatTimeFake) add(m ...map[string]string) {
	f.Lock()
	defer f.Unlock()
	f.messages = append(f.messages, m...)
}

func said(role, text, ts string) map[string]string {
	m := map[string]string{"role": role, "text": text, "seat": "assistant"}
	if ts != "" {
		m["ts"] = ts
	}
	return m
}

func chatTimePage(t *testing.T, f *chatTimeFake, before ...chromedp.Action) (context.Context, string) {
	t.Helper()
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/today/chat/messages" {
				next.ServeHTTP(w, r)
				return
			}
			if r.Method == http.MethodPost {
				var body struct{ Text string }
				json.NewDecoder(r.Body).Decode(&body)
				f.Lock()
				f.posts = append(f.posts, body.Text)
				hold := f.hold
				f.Unlock()
				if hold != nil {
					select {
					case <-hold:
					case <-r.Context().Done():
						return
					}
				}
				f.add(said("owner", body.Text, "2027-03-10T18:00:00Z"))
			}
			f.Lock()
			defer f.Unlock()
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"working": true, "messages": f.messages,
				"seats": []any{map[string]any{"id": "assistant", "name": "Ada", "live": true}}})
		})
	}
	base, ctx, errs := todayDOMEnv(t, "<p>Feed</p>", wrap)
	t.Cleanup(func() { assertNoJSErrors(t, "chat time", errs()) })
	setup := []chromedp.Action{
		emulation.SetTimezoneOverride("Asia/Kolkata"),
		emulation.SetLocaleOverride().WithLocale("en-US"),
		chromedp.ActionFunc(func(ctx context.Context) error {
			_, err := page.AddScriptToEvaluateOnNewDocument(chatTimeClock).Do(ctx)
			return err
		}),
	}
	if err := chromedp.Run(ctx, append(append(setup, before...), chromedp.Navigate(base+"/today/"))...); err != nil {
		t.Fatal(err)
	}
	return ctx, base
}

// chatLines is what stands in the list: D: a day line, M: a message with the
// time at its end, "-" where it has none.
const chatLines = `Array.from(document.querySelectorAll('#today-chat-list > :is(.tc-day,.tc-msg)'), e => {
	if (e.classList.contains('tc-day')) return 'D:' + e.textContent;
	const times = e.querySelectorAll('time');
	if (times.length > 1 || times.length === 1 && !e.lastElementChild.contains(times[0])) return 'M:misplaced';
	return 'M:' + (times[0]?.textContent.replace(/\s/g, ' ') || '-');
}).join('|')`

func waitLines(want string) chromedp.Action {
	b, _ := json.Marshal(want)
	return chromedp.Poll("("+chatLines+")==="+string(b), nil)
}

func chatEval[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	var v T
	useChat(t, ctx, chromedp.Evaluate(expr, &v))
	return v
}

// fullShown lists which messages show the full time, by index.
const fullShown = `Array.from(document.querySelectorAll('.tc-time'), (b, i) =>
	getComputedStyle(b, '::after').display === 'block' ? i : '').join('')`

func waitShown(want string) chromedp.Action {
	b, _ := json.Marshal(want)
	return chromedp.Poll("("+fullShown+")==="+string(b), nil)
}

func TestChatTimeAndDayLines(t *testing.T) {
	f := &chatTimeFake{}
	f.add(
		said("owner", "Old question", "2027-03-01T05:00:00Z"),
		said("assistant", "Old **answer**", "2027-03-01T05:05:00.123456789Z"),
		// 8 March in UTC, already 9 March where the reader is.
		said("owner", "Night question", "2027-03-08T20:00:00Z"),
		said("assistant", "After midnight", "2027-03-09T19:00:00Z"),
		said("owner", "No time", ""),
		said("assistant", "Zero time", "0001-01-01T00:00:00Z"),
		said("assistant", "Bad time", "soon"),
		said("owner", "Date only", "2027-03-10"),
		said("owner", "Late question", "2027-03-10T17:00:00+00:00"),
	)
	ctx, _ := chatTimePage(t, f)
	useChat(t, ctx,
		waitLines("D:Today|M:12:30 AM|M:-|M:-|M:-|M:-|M:10:30 PM"),
		clickStill("#today-chat-history .tc-messages-link"),
		waitLines("D:March 1, 2027|M:10:30 AM|M:10:35 AM|D:Yesterday|M:1:30 AM|D:Today|M:12:30 AM|M:-|M:-|M:-|M:-|M:10:30 PM"),
	)

	got := chatEval[[]string](t, ctx, `(()=>{const b=document.querySelector('.tc-time');
		return [b.getAttribute('aria-label'), b.dataset.full, b.querySelector('time').getAttribute('datetime'), b.type, b.tagName]})()`)
	for _, part := range []string{"Posted Monday, March 1, 2027", "10:30"} {
		if !strings.Contains(got[0], part) {
			t.Errorf("label %q lacks %q", got[0], part)
		}
	}
	if "Posted "+got[1] != got[0] || got[2] != "2027-03-01T05:00:00.000Z" || got[3] != "button" {
		t.Errorf("time element: %q", got)
	}

	// The words of each message are as before; a selection copies no time or
	// day line.
	text := chatEval[string](t, ctx, `Array.from(document.querySelectorAll('.tc-msg'), e => {
		const c = e.cloneNode(true); c.querySelector('.tc-time')?.remove(); return c.textContent.trim()}).join('|')`)
	if want := "Old question|Old answer|Night question|After midnight|No time|Zero time|Bad time|Date only|Late question"; text != want {
		t.Errorf("text %q", text)
	}
	copied := chatEval[string](t, ctx, `(()=>{const s=getSelection();s.selectAllChildren(document.querySelector('#today-chat-list'));
		const out=s.toString();s.removeAllRanges();return out})()`)
	for _, want := range []string{"Old question", "Late question"} {
		if !strings.Contains(copied, want) {
			t.Errorf("selection lacks %q: %q", want, copied)
		}
	}
	for _, not := range []string{"10:30", "Today", "Yesterday", "2027"} {
		if strings.Contains(copied, not) {
			t.Errorf("selection holds %q: %q", not, copied)
		}
	}

	// At midnight the open page renames its days.
	useChat(t, ctx, chromedp.Evaluate(`window.__shift = 3600000`, nil),
		waitLines("D:March 1, 2027|M:10:30 AM|M:10:35 AM|D:March 9, 2027|M:1:30 AM|D:Yesterday|M:12:30 AM|M:-|M:-|M:-|M:-|M:10:30 PM"))
}

func TestChatTimeFullOnFocus(t *testing.T) {
	f := &chatTimeFake{}
	f.add(said("owner", "One", "2027-03-10T05:00:00Z"), said("assistant", "Two", "2027-03-10T06:00:00Z"))
	ctx, _ := chatTimePage(t, f)
	useChat(t, ctx, waitLines("D:Today|M:10:30 AM|M:11:30 AM"), waitShown(""),
		chromedp.Focus("#today-chat-input", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('.tc-time').focus()`, nil),
		chromedp.KeyEvent(kb.Tab), waitShown("1"),
		// A new message redraws the list; the focus and the full time stay.
		chromedp.ActionFunc(func(context.Context) error {
			f.add(said("assistant", "Three", "2027-03-10T07:00:00Z"))
			return nil
		}),
		waitLines("D:Today|M:10:30 AM|M:11:30 AM|M:12:30 PM"),
		chromedp.Poll(`document.activeElement === document.querySelectorAll('.tc-time')[1]`, nil), waitShown("1"),
		chromedp.KeyEvent(kb.Tab), waitShown("2"),
		// Enter keeps it open after the focus has left; a click elsewhere ends it.
		chromedp.KeyEvent(kb.Enter), chromedp.Focus("#today-chat-input", chromedp.ByQuery), waitShown("2"),
		chromedp.Click("#today-chat-input", chromedp.ByQuery), waitShown(""),
	)
}

// Two messages of one role can carry the very same time.
func TestChatTimeSameTimeTwice(t *testing.T) {
	f := &chatTimeFake{}
	f.add(said("assistant", "Reply 4", "2027-03-10T06:00:00Z"), said("assistant", "Reply 5", "2027-03-10T06:00:00Z"))
	ctx, _ := chatTimePage(t, f)
	const open = `Array.from(document.querySelectorAll('.tc-time'), b => +b.hasAttribute('data-open')).join('')`
	useChat(t, ctx, waitLines("D:Today|M:11:30 AM|M:11:30 AM"),
		chromedp.Evaluate(`(b=>{b.focus();b.click()})(document.querySelectorAll('.tc-time')[1])`, nil),
		chromedp.Poll(open+`==='01'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.ActionFunc(func(context.Context) error {
			f.add(said("assistant", "Reply 6", "2027-03-10T06:00:00Z"))
			return nil
		}),
		waitLines("D:Today|M:11:30 AM|M:11:30 AM|M:11:30 AM"),
		chromedp.Poll(open+`==='010' && document.activeElement === document.querySelectorAll('.tc-time')[1]`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
}

func TestChatTimeFullOnTapAtPhoneWidth(t *testing.T) {
	f := &chatTimeFake{}
	f.add(said("assistant", "Hi", "2027-03-09T05:00:00Z"), said("owner", "Ok", "2027-03-10T05:00:00Z"),
		said("assistant", strings.Repeat("w", 300)+"\n\n| a | b |\n|---|---|\n| 1 | 2 |", "2027-03-10T06:00:00Z"),
		// The longest names a date can have.
		said("owner", "Last", "2027-09-29T17:59:00Z"))
	ctx, _ := chatTimePage(t, f, chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile, chromedp.EmulateTouch))
	// The page above the chat still fills in at first, and right after a scroll
	// the browser hits what was there before: tap only what has stood still.
	tap := func(selector string) chromedp.Action {
		q, _ := json.Marshal(selector)
		var at []float64
		return chromedp.Tasks{
			chromedp.ScrollIntoView(selector, chromedp.ByQuery),
			chromedp.Poll(`(s=>{const r=document.querySelector(s).getBoundingClientRect(),now=performance.now(),key=s+[r.x,r.y,r.width,r.height];
				if(window.stillAt!==key){window.stillAt=key;window.stillSince=now}
				return now-window.stillSince>200&&[r.x+r.width/2,r.y+r.height/2]})(`+string(q)+`)`, &at, chromedp.WithPollingTimeout(5*time.Second)),
			chromedp.ActionFunc(func(ctx context.Context) error {
				if err := input.DispatchTouchEvent(input.TouchStart, []*input.TouchPoint{{X: at[0], Y: at[1]}}).Do(ctx); err != nil {
					return err
				}
				return input.DispatchTouchEvent(input.TouchEnd, []*input.TouchPoint{}).Do(ctx)
			}),
		}
	}
	useChat(t, ctx,
		chromedp.Poll(`document.querySelectorAll('.tc-time').length === 3`, nil),
		tap("#today-chat-history .tc-messages-link"),
		chromedp.Poll(`document.querySelectorAll('.tc-time').length === 4`, nil),
		waitShown(""),
	)
	first := `.tc-msg:not(.tc-owner) .tc-time`
	useChat(t, ctx, tap(first), waitShown("0"), tap(first), waitShown(""),
		tap(first), waitShown("0"), tap(".tc-owner .tc-time"), waitShown("1"),
		tap("#today-chat-input"), waitShown(""))

	if small := chatEval[int](t, ctx, `Array.from(document.querySelectorAll('.tc-time')).filter(b => b.getBoundingClientRect().height < 24).length`); small != 0 {
		t.Errorf("%d tap targets under 24px", small)
	}
	// With every full time open, nothing scrolls sideways and each stays in the
	// list. A pseudo-element has no box to read, so it is taken from its style.
	bad := chatEval[string](t, ctx, `(()=>{const list=document.querySelector('#today-chat-list'),frame=list.getBoundingClientRect(),out=[];
		list.querySelectorAll('.tc-time').forEach((b,i)=>{b.dataset.open='';
			const m=b.parentElement.getBoundingClientRect(),w=parseFloat(getComputedStyle(b,'::after').width),
				left=b.parentElement.classList.contains('tc-owner')?m.right-w:m.left;
			if(!(w>0)||left<frame.left||left+w>frame.right)out.push(i+': '+left+' '+w+' in '+frame.left+' '+frame.right)});
		if(list.scrollWidth>list.clientWidth)out.push('list '+list.scrollWidth+' > '+list.clientWidth);
		if(document.documentElement.scrollWidth>390)out.push('page '+document.documentElement.scrollWidth);
		return out.join('; ')})()`)
	if bad != "" {
		t.Error(bad)
	}
}

func TestChatTimeAfterStreaming(t *testing.T) {
	f := &chatTimeFake{hold: make(chan struct{})}
	release := sync.OnceFunc(func() { close(f.hold) })
	t.Cleanup(release)
	ctx, _ := chatTimePage(t, f)
	useChat(t, ctx, chromedp.Poll(`document.querySelector('#today-chat-list').textContent.includes('Ada is working')`, nil),
		typeChat("  Hello there"), chromedp.KeyEvent(kb.Enter),
		// On its way: not yet a stored message, so no time.
		waitLines("M:-"), chromedp.Poll(`document.querySelector('.tc-msg').textContent.includes('Sending…')`, nil),
		chromedp.ActionFunc(func(context.Context) error { release(); return nil }),
		waitLines("D:Today|M:11:30 PM"),
		// The answer being written is a "working" line without a time.
		chromedp.Poll(`(n=>n?.textContent.includes('is working') && !n.querySelector('time'))(document.querySelector('#today-chat-list > .tc-empty'))`, nil),
		chromedp.ActionFunc(func(context.Context) error {
			f.add(said("assistant", "All done", "2027-03-10T18:01:00Z"))
			return nil
		}),
		waitLines("D:Today|M:11:30 PM|M:11:31 PM"),
	)
	f.Lock()
	defer f.Unlock()
	if len(f.posts) != 1 || f.posts[0] != "  Hello there" {
		t.Fatalf("sent %q", f.posts)
	}
}
