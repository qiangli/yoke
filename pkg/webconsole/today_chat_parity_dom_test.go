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

func pollWithin(js string, d time.Duration) chromedp.Action {
	return chromedp.Poll(js, nil, chromedp.WithPollingTimeout(d))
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
	// Use a benign title for the owner parity list picture; the XSS markup
	// fixture stays in TestDOMMessageConversations.
	fix.mu.Lock()
	for i := range fix.list {
		if fix.list[i].ID == "direct:key-ada" {
			fix.list[i].Title = "Morning check-in with Ada"
			fix.list[i].AutoTitle = "Morning check-in with Ada"
		}
	}
	fix.mu.Unlock()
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
		poll(`document.querySelectorAll('#cv-list .cv-row').length===5&&!document.querySelector('#cv-list').innerText.includes('onerror')`),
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
// direct chats, conversations and groups, but composer, new group and rename
// are hidden (also on direct view and after coming back from a group), and a
// forced send sends nothing. A phone with write right but no Team right sees
// one line naming the missing permission and where to grant it, and keeps
// direct messaging. Without the read right it gets no rooms.
func TestDOMChatPhoneRights(t *testing.T) {
	base, ctx, srv, fix := startConversationsDOM(t)
	srv.mu.Lock()
	srv.phoneUA, srv.phoneRead, srv.phoneWrite = true, true, false
	srv.mu.Unlock()
	if err := asPhone(ctx); err != nil {
		t.Fatal(err)
	}
	atViewport(t, ctx, 390)

	// 1. Direct view with read right only: no composer, no sending.
	useChat(t, ctx,
		chromedp.Navigate(base+"/today/"),
		seeChat("Recent Ada hello"),
		poll(`document.querySelector('#today-chat-form').hidden&&document.querySelector('#today-chat-send').disabled&&
			document.querySelector('#today-chat-new-message').hidden&&!!document.querySelector('.tc-room-row[data-room="room-a"]')`),
		chromedp.Evaluate(`(()=>{const i=document.querySelector('#today-chat-input');i.value='forced direct';
			document.querySelector('#today-chat-form').requestSubmit();return true})()`, nil),
		chromedp.Sleep(400*time.Millisecond),
		poll(`document.querySelector('#today-chat-form').hidden&&document.querySelector('#today-chat-send').disabled`),
	)

	// 2. Messages list & open group with read right only: no rename, no composer.
	useChat(t, ctx,
		chromedp.Navigate(base+"/mb/"),
		poll(`document.querySelectorAll('#cv-list .cv-row').length===5&&!document.querySelector('.cv-rename')`),
		clickStill(`.cv-row[data-conversation="group:room-a"] .cv-open`), leavePage(),
		poll(`document.querySelector('#today-chat-list')?.innerText.includes('Answer in room-a')&&
			document.querySelector('#today-chat-form').hidden&&document.querySelector('#today-chat-send').disabled&&
			document.querySelector('#today-chat-new-message').hidden&&
			!!document.querySelector('.tc-room-row[data-room="room-b"]')&&!!document.querySelector('#today-chat-recipients .tc-rcpt-summary')`),
	)
	focusChatCardAtViewport(t, ctx, 390, 844)
	maybeCaptureChatmailShot(t, ctx, "parity-phone-390-readonly.png")
	useChat(t, ctx,
		chromedp.Evaluate(`(()=>{const i=document.querySelector('#today-chat-input');i.value='forced group';
			document.querySelector('#today-chat-form').requestSubmit();
			document.querySelector('#today-chat-new-message').click();return true})()`, nil),
		chromedp.Sleep(400*time.Millisecond),
		poll(`document.querySelector('#today-chat-form').hidden&&!document.querySelector('#today-chat-add-to')`),
	)

	// 3. Coming back from a group to direct chat (via participant tap and via
	// the agent picker): still no composer and no sending.
	useChat(t, ctx,
		clickStill(`#today-chat-recipients .tc-rcpt-summary button.tc-chip-name[data-member="biba"]`),
		poll(`!document.querySelector('#today-chat-back').hidden&&
			document.querySelector('#today-chat-form').hidden&&document.querySelector('#today-chat-send').disabled`),
		chromedp.Evaluate(`(()=>{const i=document.querySelector('#today-chat-input');i.value='forced after tap';
			document.querySelector('#today-chat-form').requestSubmit();return true})()`, nil),
		chromedp.Sleep(400*time.Millisecond),
		clickStill("#today-chat-agent"),
		clickStill(`.tc-agent[data-agent="key-ada"]`),
		poll(`document.querySelector('#today-chat-title')?.textContent==='Ada'&&
			document.querySelector('#today-chat-form').hidden&&document.querySelector('#today-chat-send').disabled`),
		chromedp.Evaluate(`(()=>{const i=document.querySelector('#today-chat-input');i.value='forced after picker';
			document.querySelector('#today-chat-form').requestSubmit();return true})()`, nil),
		chromedp.Sleep(400*time.Millisecond),
	)
	srv.mu.Lock()
	posts, creates, dms := len(srv.roomPosts), len(srv.roomCreates), len(srv.dmPosts)
	srv.mu.Unlock()
	fix.mu.Lock()
	renames := len(fix.renames)
	fix.mu.Unlock()
	if posts+creates+renames+dms != 0 {
		t.Fatalf("read right wrote: posts=%d creates=%d renames=%d dms=%d", posts, creates, renames, dms)
	}

	// 4. Write right without Team right: direct chat keeps its composer and
	// sends; new group stays hidden and one line names the missing Team
	// permission and Phone access on the computer.
	srv.mu.Lock()
	srv.phoneWrite, srv.phoneDenyTeam = true, true
	srv.mu.Unlock()
	useChat(t, ctx,
		chromedp.Navigate(base+"/today/"),
		seeChat("Recent Ada hello"),
		poll(`(()=>{
			const h=document.querySelector('#today-chat-team-hint');
			const f=document.querySelector('#today-chat-form');
			const s=document.querySelector('#today-chat-send');
			const n=document.querySelector('#today-chat-new-message');
			return !!h&&!h.hidden&&h.textContent.includes('Team')&&h.textContent.includes('Phone access')&&
				h.getBoundingClientRect().right<=window.innerWidth+1&&
				!f.hidden&&!s.disabled&&n.hidden;
		})()`),
		typeChat("Direct with write right"),
		clickStill("#today-chat-send"),
		seeChat("Direct with write right"),
	)
	srv.mu.Lock()
	dmsAfterWrite := len(srv.dmPosts)
	srv.mu.Unlock()
	if dmsAfterWrite != 1 {
		t.Fatalf("phone with write right sent %d direct message(s), want 1", dmsAfterWrite)
	}

	// With Team right granted, the hint disappears and new group appears.
	srv.mu.Lock()
	srv.phoneDenyTeam = false
	srv.mu.Unlock()
	useChat(t, ctx,
		chromedp.Navigate(base+"/today/"),
		seeChat("Recent Ada hello"),
		poll(`document.querySelector('#today-chat-team-hint').hidden&&!document.querySelector('#today-chat-new-message').hidden`),
	)

	// 5. No read right (legacy today-only phone): no rooms fetched, direct
	// chat composer still kept.
	srv.mu.Lock()
	srv.phoneRead, srv.phoneWrite = false, false
	srv.roomListHits = 0
	srv.mu.Unlock()
	useChat(t, ctx,
		chromedp.Navigate(base+"/today/"),
		seeChat("Recent Ada hello"),
		chromedp.Sleep(500*time.Millisecond),
		poll(`!document.querySelector('.tc-room-row')&&document.querySelector('#today-chat-new-message').hidden&&
			document.querySelector('#today-chat-team-hint').hidden&&
			!document.querySelector('#today-chat-form').hidden&&!document.querySelector('#today-chat-send').disabled`),
	)
	srv.mu.Lock()
	hits := srv.roomListHits
	srv.mu.Unlock()
	if hits != 0 {
		t.Fatalf("phone without the read right fetched rooms %d times", hits)
	}
}

// A-268: removing the phone while a conversation is open ends its stream
// and clears titles and messages from the phone's page; an open group clears
// at once while the owner's computer goes on; direct chat, the Messages list
// and a closed chat clear within 5 seconds (bounded at 6s in test) while
// visible, and at once when the page returns to the foreground.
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
		pollWithin(`(()=>{const t=document.body.innerText;
			return !t.includes('Answer in room-a')&&!t.includes('Which release goes out first?')&&!t.includes('Who reviews the budget?')&&
				!document.querySelector('.tc-room-row')&&document.querySelector('#today-chat-form').hidden&&
				document.querySelector('#today-chat-back').hidden&&!document.querySelector('#today-chat-recipients .tc-chip-name')&&
				!t.includes('Recent Ada hello')})()`, 3*time.Second),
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

	// Helper to run one removal view on a fresh paired phone session.
	phoneSession := func(t *testing.T, idleDirect bool) (string, context.Context, *mockChatmailServer) {
		t.Helper()
		b, c, s, _ := startConversationsDOM(t)
		s.mu.Lock()
		s.phoneUA, s.phoneRead, s.phoneWrite = true, true, true
		if idleDirect {
			for _, seat := range s.seats {
				seat["live"] = false
			}
		}
		s.mu.Unlock()
		if err := asPhone(c); err != nil {
			t.Fatal(err)
		}
		atViewport(t, c, 390)
		return b, c, s
	}

	const hideTab = `(()=>{window.__fakeHidden=true;Object.defineProperty(document,'hidden',{configurable:true,get:()=>window.__fakeHidden});return true})()`
	const showTab = `(()=>{window.__fakeHidden=false;document.dispatchEvent(new Event('visibilitychange'));return true})()`

	// Direct chat (visible, even with no running agent that desktop polls at 15s):
	// clears within 6s.
	t.Run("direct_visible", func(t *testing.T) {
		b, c, s := phoneSession(t, true)
		useChat(t, c,
			chromedp.Navigate(b+"/today/"),
			seeChat("Recent Ada hello"),
			poll(`!!document.querySelector('.tc-room-row[data-room="room-a"]')`),
		)
		s.revoke()
		useChat(t, c, pollWithin(`!document.body.innerText.includes('Recent Ada hello')&&
			!document.querySelector('.tc-room-row')&&document.querySelector('#today-chat-form').hidden`, 6*time.Second))
	})

	// Messages list (visible): clears within 6s.
	t.Run("messages_list_visible", func(t *testing.T) {
		b, c, s := phoneSession(t, false)
		useChat(t, c,
			chromedp.Navigate(b+"/mb/"),
			poll(`document.querySelectorAll('#cv-list .cv-row').length===5&&document.body.innerText.includes('Who reviews the budget?')`),
		)
		s.revoke()
		useChat(t, c, pollWithin(`(()=>{const t=document.body.innerText;
			return document.querySelectorAll('#cv-list .cv-row').length===0&&
				!t.includes('Who reviews the budget?')&&!t.includes('Which release goes out first?')&&
				!t.includes("Dora's old question")})()`, 6*time.Second))
	})

	// Closed chat (visible): clears within 6s.
	t.Run("closed_chat_visible", func(t *testing.T) {
		b, c, s := phoneSession(t, false)
		useChat(t, c,
			chromedp.Navigate(b+"/mb/"),
			poll(`document.querySelectorAll('#cv-list .cv-row').length===5`),
			clickStill(`.cv-row[data-conversation="direct:key-dora"] .cv-open`),
			poll(`!document.querySelector('#cv-read').hidden&&document.body.innerText.includes('Note for Dora')`),
		)
		s.revoke()
		useChat(t, c, pollWithin(`(()=>{const t=document.body.innerText;
			return document.querySelector('#cv-read').hidden&&!document.querySelector('#cv-read').childElementCount&&
				!t.includes("Dora's old question")&&!t.includes('Note for Dora')&&!t.includes('answer')})()`, 6*time.Second))
	})

	// Returning to the foreground clears at once on both Today (direct chat)
	// and Messages (closed chat / list).
	t.Run("foreground_direct", func(t *testing.T) {
		b, c, s := phoneSession(t, true)
		useChat(t, c,
			chromedp.Navigate(b+"/today/"),
			seeChat("Recent Ada hello"),
			chromedp.Evaluate(hideTab, nil),
		)
		s.revoke()
		time.Sleep(300 * time.Millisecond)
		useChat(t, c,
			chromedp.Evaluate(showTab, nil),
			pollWithin(`!document.body.innerText.includes('Recent Ada hello')&&
				!document.querySelector('.tc-room-row')&&document.querySelector('#today-chat-form').hidden`, 2*time.Second),
		)
	})

	t.Run("foreground_closed_chat", func(t *testing.T) {
		b, c, s := phoneSession(t, false)
		useChat(t, c,
			chromedp.Navigate(b+"/mb/"),
			poll(`document.querySelectorAll('#cv-list .cv-row').length===5`),
			clickStill(`.cv-row[data-conversation="direct:key-dora"] .cv-open`),
			poll(`!document.querySelector('#cv-read').hidden&&document.body.innerText.includes('Note for Dora')`),
			chromedp.Evaluate(hideTab, nil),
		)
		s.revoke()
		time.Sleep(300 * time.Millisecond)
		useChat(t, c,
			chromedp.Evaluate(showTab, nil),
			pollWithin(`(()=>{const t=document.body.innerText;
				return document.querySelector('#cv-read').hidden&&!document.querySelector('#cv-read').childElementCount&&
					!t.includes("Dora's old question")&&!t.includes('Note for Dora')})()`, 2*time.Second),
		)
	})
}
