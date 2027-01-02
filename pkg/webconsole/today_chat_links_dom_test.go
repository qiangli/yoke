// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/bus"
)

// Links instead of files (A-271, A-272). One message of the owner and one
// answer hold every kind of address; Messages shows the owner's post.
const linksOwnerText = "See https://example.com/docs. Also bashy://studio/files-notes/plan.md, and (https://example.org/a_(b)) " +
	"javascript:alert(1) data:text/html,x file:///etc/passwd https://user@evil.example/ https://ex\u200bample.com/ " +
	"/Users/someone/notes.txt ~/plan.md https://\u0430pple.com/ [paypal.com](https://evil.example/login) [click](javascript:alert(1))"

const linksAnswerText = "**Docs**: [guide](https://example.com/guide) and https://example.net/x. Code `https://code.example/` stays. " +
	"[bad](javascript:alert(1)) [local](file:///etc/hosts) bashy://host/files-a/b"

// linksDrawn: every link in the chosen messages as text=>href, then whether
// all open only in a new tab without opener or referrer, whether anything was
// loaded from a linked host, and whether the page has an image or a frame.
const linksDrawnJS = `((sel)=>{
	const out=[...document.querySelectorAll(sel)].map(m=>[...m.querySelectorAll('a')].map(a=>a.textContent+'=>'+a.getAttribute('href')).join(' ; '));
	const all=[...document.querySelectorAll(sel+' a')];
	const safe=all.every(a=>a.target==='_blank'&&a.rel==='noopener noreferrer');
	const loaded=performance.getEntriesByType('resource').some(e=>/example|evil|studio|xn--/.test(e.name));
	const media=[...document.querySelectorAll(sel)].some(m=>m.querySelector('img,iframe,video,audio,object,embed'));
	return out.join('\n')+'\n'+safe+'|'+loaded+'|'+media;
})`

func wantOwnerLinks(t *testing.T, where, got string) {
	t.Helper()
	for _, want := range []string{
		"https://example.com/docs=>https://example.com/docs",
		"bashy://studio/files-notes/plan.md=>bashy://studio/files-notes/plan.md",
		"https://example.org/a_(b)=>https://example.org/a_(b)",
		"https://xn--pple-43d.com/=>https://xn--pple-43d.com/",
		"paypal.com (https://evil.example/login)=>https://evil.example/login",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%s: links lack %q:\n%s", where, want, got)
		}
	}
	for _, not := range []string{"javascript", "data:", "file:", "user@", "ex\u200bample", "/Users/", "plan.md=>~", "docs.=>", "plan.md,=>", "(b))"} {
		if strings.Contains(got, not) {
			t.Errorf("%s: %q became a link:\n%s", where, not, got)
		}
	}
	if !strings.HasSuffix(got, "\ntrue|false|false") {
		t.Errorf("%s: want safe links, nothing loaded, no media:\n%s", where, got)
	}
}

func TestDOMChatLinks(t *testing.T) {
	f := &chatTimeFake{}
	f.add(said("owner", linksOwnerText, "2027-03-10T05:00:00Z"), said("assistant", linksAnswerText, "2027-03-10T05:01:00Z"))
	ctx, _ := chatTimePage(t, f)
	for _, w := range []int64{1280, 390} {
		atViewport(t, ctx, w)
		var got string
		useChat(t, ctx, chromedp.Poll(`document.querySelectorAll('.tc-msg').length===2`, nil),
			chromedp.Evaluate(linksDrawnJS+`('.tc-msg')`, &got))
		lines := strings.SplitN(got, "\n", 2)
		if len(lines) < 2 {
			t.Fatalf("%d: %q", w, got)
		}
		wantOwnerLinks(t, "chat", lines[0]+"\n"+strings.SplitN(got, "\n", 3)[2])
		answer := strings.SplitN(lines[1], "\n", 2)[0]
		if want := "guide (https://example.com/guide)=>https://example.com/guide ; https://example.net/x=>https://example.net/x ; bashy://host/files-a/b=>bashy://host/files-a/b"; answer != want {
			t.Errorf("%d: answer links\n got %q\nwant %q", w, answer, want)
		}
		var text string
		useChat(t, ctx, chromedp.Evaluate(`document.querySelectorAll('.tc-msg')[1].textContent`, &text))
		for _, want := range []string{"[bad](javascript:alert(1))", "https://code.example/", "[local](file:///etc/hosts)"} {
			if !strings.Contains(text, want) {
				t.Errorf("%d: answer lacks the plain %q: %q", w, want, text)
			}
		}
		if dir := os.Getenv("CHATMAIL_SHOTS_DIR"); dir != "" {
			var shot []byte
			if err := chromedp.Run(ctx, chromedp.FullScreenshot(&shot, 90)); err == nil {
				os.WriteFile(filepath.Join(dir, "links-chat-"+map[int64]string{1280: "computer-1280", 390: "phone-390"}[w]+".png"), shot, 0o644)
			}
		}
	}

	// Messages draws the post with the same function.
	boardInTemp(t, bus.Post{From: "moss", To: "all", Topic: "mb", Body: linksOwnerText})
	base, mctx, errs := domEnvWrapped(t, Options{Panels: []Panel{{Name: "mb", Label: "Messages", Path: "/mb/", Available: true}}}, nil)
	t.Cleanup(func() { assertNoJSErrors(t, "messages links", errs()) })
	for _, w := range []int64{1280, 390} {
		var got string
		if err := chromedp.Run(mctx, chromedp.EmulateViewport(w, 844), chromedp.Navigate(base+"/mb/#posts"),
			chromedp.Evaluate(`sessionStorage.setItem('mb.tab','posts')`, nil), chromedp.Reload(),
			chromedp.WaitReady(".mb-post .body", chromedp.ByQuery),
			chromedp.Evaluate(linksDrawnJS+`('.mb-post .body')`, &got)); err != nil {
			t.Fatalf("messages %d: %v", w, err)
		}
		wantOwnerLinks(t, "messages", got)
	}
}

func TestDOMChatFileRefused(t *testing.T) {
	f := &chatTimeFake{}
	ctx, _ := chatTimePage(t, f)
	const dropJS = `((sel, kind)=>{
		const input=document.querySelector(sel); input.value='keep this';
		const dt=new DataTransfer(); dt.items.add(new File(['x'],'photo.png',{type:'image/png'}));
		const e=kind==='paste'?new ClipboardEvent('paste',{clipboardData:dt,bubbles:true,cancelable:true})
			:new DragEvent(kind,{dataTransfer:dt,bubbles:true,cancelable:true});
		input.dispatchEvent(e); return e.defaultPrevented+'|'+input.value;
	})`
	for _, w := range []int64{1280, 390} {
		atViewport(t, ctx, w)
		for _, kind := range []string{"drop", "paste"} {
			var got, note string
			useChat(t, ctx, chromedp.Evaluate(`document.querySelector('#today-chat-notice').replaceChildren()`, nil),
				chromedp.Evaluate(dropJS+`('#today-chat-input','`+kind+`')`, &got),
				chromedp.Evaluate(`document.querySelector('#today-chat-notice').textContent`, &note))
			if got != "true|keep this" || !strings.Contains(note, "Send a link or a path instead") {
				t.Errorf("chat %d %s: %q, notice %q", w, kind, got, note)
			}
		}
	}
	f.Lock()
	posts := len(f.posts)
	f.Unlock()
	if posts != 0 {
		t.Errorf("a refused file sent %d messages", posts)
	}

	boardInTemp(t)
	base, mctx, errs := domEnvWrapped(t, Options{Panels: []Panel{{Name: "mb", Label: "Messages", Path: "/mb/", Available: true}}}, nil)
	t.Cleanup(func() { assertNoJSErrors(t, "messages files", errs()) })
	var got, note string
	if err := chromedp.Run(mctx, chromedp.Navigate(base+"/mb/"), chromedp.WaitReady("#c-body", chromedp.ByQuery),
		chromedp.Evaluate(dropJS+`('#c-body','drop')`, &got),
		chromedp.Evaluate(`document.querySelector('#c-result').textContent`, &note)); err != nil {
		t.Fatal(err)
	}
	if got != "true|keep this" || note != "Send a link or a path instead" {
		t.Errorf("messages drop: %q, result %q", got, note)
	}
}
