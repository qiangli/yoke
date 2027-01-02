// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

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
