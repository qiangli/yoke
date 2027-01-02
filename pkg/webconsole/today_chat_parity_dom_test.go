// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// pairedPhoneUA marks the tab of the paired-phone fixture: the mock server
// answers it as the owner's directly paired phone with the rights it is
// given (phoneRead, phoneWrite); every other tab is the owner's computer.
const pairedPhoneUA = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) PairedPhone"

func asPhone(ctx context.Context) error {
	return chromedp.Run(ctx, emulation.SetUserAgentOverride(pairedPhoneUA))
}

func poll(js string) chromedp.Action {
	return chromedp.Poll(js, nil, chromedp.WithPollingTimeout(8*time.Second))
}

// parityResult is what one run of the same owner actions leaves behind:
// the requests the server received and what the page shows.
type parityResult struct {
	Creates []mockRoomCreateReq
	Posts   []struct{ RoomID, Text string }
	Renames []string
	Opens   []string
	Rooms   string
	Summary string
}

// parityRun does the same owner actions on one device at one width: a
// direct chat, a fresh group with To and Cc, the way back, the
// conversation list, rename, and opening the renamed group again.
func parityRun(t *testing.T, width int64, phone bool) parityResult {
	t.Helper()
	base, ctx, srv, fix := startConversationsDOM(t)
	device := "computer"
	if phone {
		device = "phone"
		srv.mu.Lock()
		srv.phoneUA, srv.phoneRead, srv.phoneWrite = true, true, true
		srv.mu.Unlock()
		if err := asPhone(ctx); err != nil {
			t.Fatal(err)
		}
	}
	shot := func(name string) {
		maybeCaptureChatmailShot(t, ctx, fmt.Sprintf("parity-%s-%d-%s.png", device, width, name))
	}
	atViewport(t, ctx, width)
	useChat(t, ctx,
		chromedp.Navigate(base+"/today/"),
		seeChat("Recent Ada hello"),
		poll(`!document.querySelector('#today-chat-new-message').hidden&&!!document.querySelector('.tc-room-row[data-room="room-a"]')`),
	)
	focusChatCardAtViewport(t, ctx, width, 844)
	shot("chat")

	// A fresh group with To and Cc.
	useChat(t, ctx,
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "biba"),
		selectOption("#today-chat-add-cc", "cai"),
		typeChat("Parity question"),
		clickStill("#today-chat-send"),
		seeChat("Parity question"),
		poll(`document.querySelector('#today-chat-recipients .tc-rcpt-summary')?.textContent==='Ada, Biba · Cc Cai'`),
	)
	focusChatCardAtViewport(t, ctx, width, 844)
	shot("group")

	// The way back: a name in the group, then back to the same group.
	useChat(t, ctx,
		clickStill(`#today-chat-recipients .tc-rcpt-summary button.tc-chip-name[data-member="biba"]`),
		poll(`!document.querySelector('#today-chat-back').hidden`),
		clickStill(`#today-chat-back-button`),
		poll(`document.querySelector('#today-chat-back').hidden&&document.querySelector('#today-chat-list')?.innerText.includes('Parity question')`),
	)

	// The conversation list and rename.
	useChat(t, ctx,
		chromedp.Navigate(base+"/mb/"),
		poll(`document.querySelectorAll('#cv-list .cv-row').length===5`),
		clickStill(`.cv-row[data-conversation="group:room-a"] .cv-rename`),
		chromedp.WaitVisible(`.cv-row[data-conversation="group:room-a"] .cv-edit input`, chromedp.ByQuery),
		chromedp.SetValue(`.cv-row[data-conversation="group:room-a"] .cv-edit input`, "Launch plan", chromedp.ByQuery),
		chromedp.Click(`.cv-row[data-conversation="group:room-a"] .cv-edit .btn.primary`, chromedp.ByQuery),
		poll(`!document.querySelector('.cv-edit')&&document.querySelector('.cv-row[data-conversation="group:room-a"] .cv-title').textContent==='Launch plan'`),
	)
	shot("list")

	// The renamed group opens in Chat, named by its new title.
	var rooms, summary string
	useChat(t, ctx,
		clickStill(`.cv-row[data-conversation="group:room-a"] .cv-open`), leavePage(),
		poll(`document.querySelector('#today-chat-list')?.innerText.includes('Answer in room-a')&&!document.querySelector('#today-chat-form').hidden`),
		poll(`document.querySelector('.tc-room-row[data-room="room-a"] .tc-room-title')?.textContent==='Launch plan'`),
		chromedp.Evaluate(`[...document.querySelectorAll('.tc-room-row')].map(r=>r.dataset.room+'='+r.querySelector('.tc-room-title').textContent).join(',')`, &rooms),
		chromedp.Evaluate(`document.querySelector('#today-chat-recipients .tc-rcpt-summary')?.textContent||''`, &summary),
	)
	srv.mu.Lock()
	defer srv.mu.Unlock()
	fix.mu.Lock()
	defer fix.mu.Unlock()
	return parityResult{
		Creates: append([]mockRoomCreateReq{}, srv.roomCreates...),
		Posts:   append([]struct{ RoomID, Text string }{}, srv.roomPosts...),
		Renames: append([]string{}, fix.renames...),
		Opens:   append([]string{}, fix.opens...),
		Rooms:   rooms,
		Summary: summary,
	}
}

// A-270 (computer and directly paired phone): the same actions on the same
// page give the same result, at 1280 on the computer and at 390 on the
// paired-phone fixture (not a narrow desktop window).
func TestDOMChatMessagesParity(t *testing.T) {
	computer := parityRun(t, 1280, false)
	phone := parityRun(t, 390, true)
	c, _ := json.Marshal(computer)
	p, _ := json.Marshal(phone)
	if string(c) != string(p) {
		t.Fatalf("computer and phone differ:\ncomputer %s\nphone    %s", c, p)
	}
	if len(computer.Creates) != 1 || strings.Join(computer.Creates[0].ChatTo, ",") != "ada,biba" || strings.Join(computer.Creates[0].ChatCc, ",") != "cai" ||
		len(computer.Posts) != 1 || computer.Posts[0].Text != "Parity question" ||
		strings.Join(computer.Renames, ",") != "group:room-a=Launch plan" || !strings.Contains(computer.Rooms, "room-a=Launch plan") {
		t.Fatalf("unexpected result: %s", c)
	}
}

// A-267 on the page: a paired phone with only the read right reads the same
// conversations and groups, but composer, new group and rename are hidden,
// and a forced send sends nothing. Without the read right it gets no rooms.
func TestDOMChatPhoneRights(t *testing.T) {
	base, ctx, srv, fix := startConversationsDOM(t)
	srv.mu.Lock()
	srv.phoneUA, srv.phoneRead, srv.phoneWrite = true, true, false
	srv.mu.Unlock()
	if err := asPhone(ctx); err != nil {
		t.Fatal(err)
	}
	atViewport(t, ctx, 390)
	useChat(t, ctx,
		chromedp.Navigate(base+"/mb/"),
		poll(`document.querySelectorAll('#cv-list .cv-row').length===5&&!document.querySelector('.cv-rename')`),
		clickStill(`.cv-row[data-conversation="group:room-a"] .cv-open`), leavePage(),
		poll(`document.querySelector('#today-chat-list')?.innerText.includes('Answer in room-a')&&
			document.querySelector('#today-chat-form').hidden&&document.querySelector('#today-chat-new-message').hidden&&
			!!document.querySelector('.tc-room-row[data-room="room-b"]')&&!!document.querySelector('#today-chat-recipients .tc-rcpt-summary')`),
	)
	focusChatCardAtViewport(t, ctx, 390, 844)
	maybeCaptureChatmailShot(t, ctx, "parity-phone-390-readonly.png")
	useChat(t, ctx,
		chromedp.Evaluate(`(()=>{const i=document.querySelector('#today-chat-input');i.value='forced';document.querySelector('#today-chat-form').requestSubmit();
			document.querySelector('#today-chat-new-message').click();return true})()`, nil),
		chromedp.Sleep(500*time.Millisecond),
		poll(`document.querySelector('#today-chat-form').hidden&&!document.querySelector('#today-chat-add-to')`),
	)
	srv.mu.Lock()
	posts, creates := len(srv.roomPosts), len(srv.roomCreates)
	srv.mu.Unlock()
	fix.mu.Lock()
	renames := len(fix.renames)
	fix.mu.Unlock()
	if posts+creates+renames != 0 {
		t.Fatalf("read right wrote: posts=%d creates=%d renames=%d", posts, creates, renames)
	}

	// No read right: no rooms, no list (Messages falls back to Posts).
	srv.mu.Lock()
	srv.phoneRead = false
	srv.roomListHits = 0
	srv.mu.Unlock()
	useChat(t, ctx,
		chromedp.Navigate(base+"/today/"),
		seeChat("Recent Ada hello"),
		chromedp.Sleep(500*time.Millisecond),
		poll(`!document.querySelector('.tc-room-row')&&document.querySelector('#today-chat-new-message').hidden`),
	)
	srv.mu.Lock()
	hits := srv.roomListHits
	srv.mu.Unlock()
	if hits != 0 {
		t.Fatalf("phone without the read right fetched rooms %d times", hits)
	}
}

// A-268: removing the phone while a conversation is open ends its stream
// and clears titles and messages from the phone's page; the owner's
// computer, open on the same group, goes on.
func TestDOMConversationPhoneRemoved(t *testing.T) {
	base, ownerCtx, srv, _ := startConversationsDOM(t)
	srv.mu.Lock()
	srv.phoneUA, srv.phoneRead, srv.phoneWrite = true, true, true
	srv.mu.Unlock()
	openA := []chromedp.Action{
		chromedp.Navigate(base + "/mb/"),
		poll(`document.querySelectorAll('#cv-list .cv-row').length===5`),
		clickStill(`.cv-row[data-conversation="group:room-a"] .cv-open`), leavePage(),
		poll(`document.querySelector('#today-chat-list')?.innerText.includes('Answer in room-a')`),
	}
	atViewport(t, ownerCtx, 1280) // the first Run holds the browser for the test
	useChat(t, ownerCtx, openA...)
	// A second browser is the phone (its own User-Agent).
	alloc, acancel := chromedp.NewExecAllocator(context.Background(), browserOpts()...)
	defer acancel()
	phoneCtx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	phoneCtx, tcancel := context.WithTimeout(phoneCtx, 90*time.Second)
	defer tcancel()
	if err := asPhone(phoneCtx); err != nil {
		t.Fatal(err)
	}
	atViewport(t, phoneCtx, 390)
	useChat(t, phoneCtx, openA...)
	useChat(t, phoneCtx, poll(`!!document.querySelector('.tc-room-row[data-room="room-b"]')`))
	srv.waitSub(t, "room-a")
	srv.mu.Lock()
	observes := srv.phoneObserves
	srv.mu.Unlock()
	if observes == 0 {
		t.Fatal("the phone never opened the room stream")
	}

	srv.revoke()
	useChat(t, phoneCtx,
		poll(`(()=>{const t=document.body.innerText;
			return !t.includes('Answer in room-a')&&!t.includes('Which release goes out first?')&&!t.includes('Who reviews the budget?')&&
				!document.querySelector('.tc-room-row')&&document.querySelector('#today-chat-form').hidden&&
				document.querySelector('#today-chat-back').hidden&&!document.querySelector('#today-chat-recipients .tc-chip-name')&&
				!t.includes('Recent Ada hello')})()`),
	)
	// Reconnects are refused: the phone opens no new stream.
	time.Sleep(2500 * time.Millisecond)
	srv.mu.Lock()
	after := srv.phoneObserves
	srv.mu.Unlock()
	if after != observes {
		t.Fatalf("the removed phone opened %d more room stream(s)", after-observes)
	}
	useChat(t, phoneCtx, poll(`!document.body.innerText.includes('Answer in room-a')`))

	// The owner's computer goes on: a new answer arrives and a send works.
	srv.pushEvent("room-a", mockRoomEvent{Speaker: "biba", Kind: "turn", Text: "Still here for the owner", TS: time.Now().UTC().Format(time.RFC3339)})
	useChat(t, ownerCtx,
		seeChat("Still here for the owner"),
		typeChat("Owner goes on"),
		clickStill("#today-chat-send"),
		seeChat("Owner goes on"),
	)
	useChat(t, phoneCtx, poll(`!document.body.innerText.includes('Still here for the owner')&&!document.body.innerText.includes('Owner goes on')`))
}
