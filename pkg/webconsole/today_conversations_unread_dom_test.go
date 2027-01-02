// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// A-273: unread conversations are bold in Messages and in the Chat list;
// opening one ends that, and another device (no browser storage) sees the
// same, because the mark is kept on the computer.
func TestDOMConversationUnread(t *testing.T) {
	base, ctx, _, fix := startConversationsDOM(t)
	fix.mu.Lock()
	for i := range fix.list {
		switch fix.list[i].ID {
		case "group:room-a", "group:room-b", "direct:key-ada":
			fix.list[i].Unread = true
		}
	}
	fix.mu.Unlock()
	shot := func(name string) {
		if dir := os.Getenv("CHATMAIL_SHOTS_DIR"); dir != "" {
			var b []byte
			if chromedp.Run(ctx, chromedp.FullScreenshot(&b, 90)) == nil {
				os.WriteFile(filepath.Join(dir, name+".png"), b, 0o644)
			}
		}
	}
	const boldRows = `[...document.querySelectorAll('#cv-list .cv-row')].map(r=>r.dataset.conversation+':'+
		getComputedStyle(r.querySelector('.cv-title')).fontWeight+(r.querySelector('.cv-unread')?'U':'')).join(',')`
	atViewport(t, ctx, 1280)
	useChat(t, ctx, chromedp.Navigate(base+"/mb/"), clickStill("#tab-conversations"),
		chromedp.Poll(boldRows+`==='group:room-b:700U,direct:key-ada:700U,group:room-a:700U,group:room-c:400,direct:key-dora:400'`, nil))
	shot("unread-messages-computer-1280")
	useChat(t, ctx, clickStill(`.cv-row[data-conversation="group:room-b"] .cv-open`), leavePage(),
		chromedp.Poll(`!!document.querySelector('.tc-room-row[data-room="room-a"].tc-new .tc-unread')&&
			!!document.querySelector('.tc-room-row[data-room="room-b"]')&&!document.querySelector('.tc-room-row[data-room="room-b"].tc-new')&&
			getComputedStyle(document.querySelector('.tc-room-row[data-room="room-a"] .tc-room-title')).fontWeight==='700'`, nil))
	fix.mu.Lock()
	reads := slices.Clone(fix.reads)
	fix.mu.Unlock()
	if !slices.Contains(reads, "group:room-b") || slices.Contains(reads, "group:room-a") {
		t.Fatalf("read marks sent: %v", reads)
	}
	// The phone: another screen, nothing kept in the browser.
	atViewport(t, ctx, 390)
	useChat(t, ctx, chromedp.Evaluate(`localStorage.clear();sessionStorage.clear()`, nil),
		chromedp.Navigate(base+"/mb/"), clickStill("#tab-conversations"),
		chromedp.Poll(boldRows+`==='group:room-b:400,direct:key-ada:700U,group:room-a:700U,group:room-c:400,direct:key-dora:400'`, nil))
	shot("unread-messages-phone-390")
}

// A-273, Gita's point 1: two views stay open, nothing is reloaded or
// cleared. A new direct reply for Ada arrives while view A is on Biba; the
// owner opens Ada in view B. After A's ordinary refresh the server's read
// mark decides: Ada is no longer bold in A, though A's own reply count for
// Ada never advanced.
func TestDOMConversationUnreadTwoViews(t *testing.T) {
	base, ctx, srv, fix := startConversationsDOM(t)
	const adaRow = `#today-chat-people .tc-agent[data-agent="key-ada"]`
	atViewport(t, ctx, 1280)
	useChat(t, ctx, chromedp.Navigate(base+"/today/"), chromedp.WaitVisible("#today-chat-card", chromedp.ByQuery),
		clickStill("#today-chat-agent"), clickStill(`#today-chat-people .tc-agent[data-agent="key-biba"]`),
		chromedp.Poll(`document.querySelector('#today-chat-people .tc-agent[data-agent="key-biba"]')?.getAttribute('aria-current')==='true'&&
			!!document.querySelector('`+adaRow+`')&&!document.querySelector('`+adaRow+`.tc-new')`, nil))

	// The reply: in the transcript and, as the server keeps it, unread.
	srv.mu.Lock()
	srv.dmMessages = append(srv.dmMessages, map[string]any{"role": "assistant", "seat": "assistant", "agent_key": "key-ada",
		"text": "NEW_ADA_REPLY", "ts": time.Now().UTC().Format(time.RFC3339)})
	srv.mu.Unlock()
	fix.mu.Lock()
	for i := range fix.list {
		if fix.list[i].ID == "direct:key-ada" {
			fix.list[i].Unread, fix.list[i].LastActivity = true, time.Now().UTC()
		}
	}
	fix.mu.Unlock()
	slow := chromedp.WithPollingTimeout(25 * time.Second)
	if err := chromedp.Run(ctx, chromedp.Poll(`!!document.querySelector('`+adaRow+`.tc-new .tc-unread')`, nil, slow)); err != nil {
		t.Fatalf("view A never showed the new reply as unread: %v", err)
	}

	// View B, a second screen of the same owner (its own browser, so view
	// A stays visible), opens Ada from Messages.
	alloc, acancel := chromedp.NewExecAllocator(context.Background(), browserOpts()...)
	defer acancel()
	tabB, closeB := chromedp.NewContext(alloc)
	defer closeB()
	tabB, tcancel := context.WithTimeout(tabB, 90*time.Second)
	defer tcancel()
	atViewport(t, tabB, 1280)
	useChat(t, tabB, chromedp.Navigate(base+"/mb/"), clickStill("#tab-conversations"),
		clickStill(`.cv-row[data-conversation="direct:key-ada"] .cv-open`), leavePage())
	fix.mu.Lock()
	reads := slices.Clone(fix.reads)
	fix.mu.Unlock()
	if !slices.Contains(reads, "direct:key-ada") {
		t.Fatalf("read marks sent: %v", reads)
	}

	// View A, still open on Biba: an ordinary refresh, no reload.
	if err := chromedp.Run(ctx, chromedp.Poll(`!!document.querySelector('`+adaRow+`')&&!document.querySelector('`+adaRow+`.tc-new')&&
		document.querySelector('#today-chat-people .tc-agent[data-agent="key-biba"]')?.getAttribute('aria-current')==='true'`, nil, slow)); err != nil {
		t.Fatalf("view A keeps Ada bold after the owner read it elsewhere: %v", err)
	}
}

// A-273, open point 2 of Links1: the direct chat the page shows when it
// loads counts as opened, but only while the page is visible. A page loaded
// in the background marks nothing until it is looked at.
func TestDOMConversationUnreadShownAtLoad(t *testing.T) {
	base, ctx, _, fix := startConversationsDOM(t)
	fix.mu.Lock()
	for i := range fix.list {
		if fix.list[i].ID == "direct:key-ada" {
			fix.list[i].Unread = true
		}
	}
	fix.mu.Unlock()
	reads := func() []string {
		fix.mu.Lock()
		defer fix.mu.Unlock()
		return slices.Clone(fix.reads)
	}
	const adaShown = `document.querySelector('#today-chat-people .tc-agent[data-agent="key-ada"]')?.getAttribute('aria-current')==='true'`
	atViewport(t, ctx, 1280)
	// Hidden first: the page loads behind another window.
	var script page.ScriptIdentifier
	if err := chromedp.Run(ctx, chromedp.ActionFunc(func(c context.Context) error {
		var err error
		script, err = page.AddScriptToEvaluateOnNewDocument(`window.__hidden=true;
			Object.defineProperty(document,'hidden',{configurable:true,get:()=>window.__hidden});
			Object.defineProperty(document,'visibilityState',{configurable:true,get:()=>window.__hidden?'hidden':'visible'});`).Do(c)
		return err
	})); err != nil {
		t.Fatal(err)
	}
	useChat(t, ctx, chromedp.Navigate(base+"/today/"), chromedp.WaitVisible("#today-chat-card", chromedp.ByQuery),
		chromedp.Poll(adaShown, nil), chromedp.Sleep(1500*time.Millisecond))
	if slices.Contains(reads(), "direct:key-ada") {
		t.Fatalf("a hidden page marked the shown chat read: %v", reads())
	}
	// Looked at: now it counts as opened.
	useChat(t, ctx, chromedp.Evaluate(`window.__hidden=false;document.dispatchEvent(new Event('visibilitychange'));true`, nil),
		chromedp.Poll(`!document.querySelector('#today-chat-people .tc-agent[data-agent="key-ada"].tc-new')`, nil))
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(reads(), "direct:key-ada") && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !slices.Contains(reads(), "direct:key-ada") {
		t.Fatalf("the shown chat was not marked read once visible: %v", reads())
	}
	// A visible page load marks it at once.
	fix.mu.Lock()
	fix.reads = nil
	for i := range fix.list {
		if fix.list[i].ID == "direct:key-ada" {
			fix.list[i].Unread = true
		}
	}
	fix.mu.Unlock()
	useChat(t, ctx, chromedp.ActionFunc(func(c context.Context) error { return page.RemoveScriptToEvaluateOnNewDocument(script).Do(c) }),
		chromedp.Reload(), chromedp.WaitVisible("#today-chat-card", chromedp.ByQuery), chromedp.Poll(adaShown, nil))
	deadline = time.Now().Add(5 * time.Second)
	for !slices.Contains(reads(), "direct:key-ada") && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if got := reads(); !slices.Contains(got, "direct:key-ada") || slices.Contains(got, "direct:key-dora") {
		t.Fatalf("read marks after a visible load: %v", got)
	}
}
