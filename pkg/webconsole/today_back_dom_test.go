// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"fmt"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// A-262: a name tapped in a group keeps "Back to the meeting" with the
// meeting's short title above both Chat and Terminal, also when the agent
// has no terminal. One tap returns to that exact group, after a reload too.
// The drafts stay separate. Choosing an agent by hand clears the link.
func TestDOMBackToMeeting(t *testing.T) {
	for _, width := range []int64{1280, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) { backToMeeting(t, width) })
	}
}

func backToMeeting(t *testing.T, width int64) {
	srv := newMockChatmailServer()
	srv.canTerminal = true
	srv.seats = []map[string]any{
		{"id": "assistant", "agent_key": "key-ada", "name": "ada", "nick": "Ada", "live": true,
			"session_key": "ada-launch", "terminal": map[string]any{"watch": true}},
		{"id": "manager:11", "agent_key": "key-biba", "name": "biba", "nick": "Biba", "live": true,
			"session_key": "biba-launch", "terminal": map[string]any{"watch": true}},
	}
	ts := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	// Two groups of the same people; the way back must name and reopen the
	// one the name was tapped in.
	for _, r := range []struct{ id, q string }{{"room-a", "Which release goes out first?"}, {"room-b", "Who reviews the budget?"}} {
		srv.rooms[r.id] = &mockRoomState{ID: r.id, Topic: "Ada and Biba", Human: "person",
			Participants: []string{"ada", "biba", "cai"}, ChatTo: []string{"ada", "biba"}, ChatCc: []string{"cai"}, Status: "open"}
		srv.roomOrder = append(srv.roomOrder, r.id)
		srv.roomEvents[r.id] = []mockRoomEvent{
			{Speaker: "person", Kind: "human", To: "ada", AlsoTo: []string{"biba"}, Text: r.q, TS: ts},
			{Speaker: "ada", Kind: "turn", Text: "Answer in " + r.id, TS: ts},
		}
	}
	_, ctx := startRoomDOM(t, srv)
	focusChatCardAtViewport(t, ctx, width, 844)
	useChat(t, ctx, chromedp.Evaluate(
		`window.__watched='';window.watchAgentTerminal=(viewer,key)=>{window.__watched=key;return{close(){},hide(){}}};true`, nil))

	// The bar sits above the Chat/Terminal tabs, inside the card, names the
	// meeting as text and does not overflow the width.
	backShown := func(title string) chromedp.Action {
		return chromedp.Poll(fmt.Sprintf(`(()=>{
			const bar=document.querySelector('#today-chat-back'),head=document.querySelector('#today-chat-head');
			const card=document.querySelector('#today-chat-card');
			if(!bar||bar.hidden||!bar.offsetHeight||!head)return false;
			const br=bar.getBoundingClientRect(),hr=head.getBoundingClientRect(),cr=card.getBoundingClientRect();
			return br.bottom<=hr.top+1&&br.left>=cr.left-1&&br.right<=cr.right+1&&
				document.querySelector('#today-chat-back-title').textContent===%q&&
				document.querySelector('#today-chat-back-title').children.length===0&&
				document.querySelectorAll('[id="today-chat-back"]').length===1&&document.querySelectorAll('[id="today-chat-back-button"]').length===1&&
				bar.querySelector('#today-chat-back-button')?.tagName==='BUTTON'&&document.querySelector('#today-chat-back-button').textContent==='Back to the meeting'&&!bar.querySelector('#today-chat-hide')&&
				document.documentElement.scrollWidth<=window.innerWidth+1;
		})()`, title), nil, chromedp.WithPollingTimeout(5*time.Second))
	}
	backGone := chromedp.Poll(`(()=>{const b=document.querySelector('#today-chat-back');return !!b&&b.hidden&&!b.offsetHeight})()`,
		nil, chromedp.WithPollingTimeout(5*time.Second))
	inRoom := func(id, draft string) chromedp.Action {
		return chromedp.Poll(fmt.Sprintf(`document.querySelector('#today-chat-title')?.textContent==='Conversation'&&
			document.querySelector('#today-chat-list').innerText.includes('Answer in %s')&&
			!document.querySelector('#today-chat-list').innerText.includes('Answer in room-'+(%q==='room-a'?'b':'a'))&&
			document.querySelector('#today-chat-input').value===%q`, id, id, draft), nil, chromedp.WithPollingTimeout(5*time.Second))
	}

	// Open the second group, leave a draft, tap Ada: Terminal opens with
	// the way back naming that group's first question.
	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-agent"),
		clickStill(`.tc-room-row[data-room="room-b"]`),
		inRoom("room-b", ""),
		typeChat("Group draft"),
		clickStill(`#today-chat-recipients .tc-rcpt-summary button.tc-chip-name[data-member="ada"]`),
		chromedp.Poll(`window.__watched==='ada-launch'&&document.querySelector('#today-chat-title')?.textContent==='Ada'&&
			document.querySelector('#today-chat-terminal').getAttribute('aria-pressed')==='true'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		backShown("Who reviews the budget?"),
	)
	maybeCaptureChatmailShot(t, ctx, fmt.Sprintf("back-terminal-%d.png", width))
	useChat(t, ctx,
		clickStill("#today-chat-chat"),
		backShown("Who reviews the budget?"),
		chromedp.Poll(`document.querySelector('#today-chat-input').value===''`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		typeChat("Ada draft"),
		// A reload keeps the way back.
		chromedp.Reload(),
		chromedp.WaitVisible("#today-chat-card", chromedp.ByQuery),
		backShown("Who reviews the budget?"),
	)
	focusChatCardAtViewport(t, ctx, width, 844)
	maybeCaptureChatmailShot(t, ctx, fmt.Sprintf("back-chat-reload-%d.png", width))
	// One tap: the exact group with its own draft; the link is gone there.
	useChat(t, ctx,
		clickStill("#today-chat-back-button"),
		inRoom("room-b", "Group draft"),
		backGone,
		// Cai is Cc and has no session: the way back stays with the
		// explanation instead of a terminal.
		clickStill(`#today-chat-recipients .tc-rcpt-summary button.tc-chip-name[data-member="cai"]`),
		chromedp.Poll(`(()=>{const idle=document.querySelector('#today-chat-card .tc-idle[aria-label="No terminal"]');
			return document.querySelector('#today-chat-title')?.textContent==='Cai'&&!!idle&&!idle.hidden})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		backShown("Who reviews the budget?"),
	)
	maybeCaptureChatmailShot(t, ctx, fmt.Sprintf("back-no-terminal-%d.png", width))
	useChat(t, ctx,
		clickStill("#today-chat-back-button"),
		inRoom("room-b", "Group draft"),
		// From the first group the link names the first group.
		clickStill("#today-chat-agent"),
		clickStill(`.tc-room-row[data-room="room-a"]`),
		inRoom("room-a", ""),
		clickStill(`#today-chat-recipients .tc-rcpt-summary button.tc-chip-name[data-member="biba"]`),
		backShown("Which release goes out first?"),
		// Choosing an agent by hand clears the link, also after a reload.
		clickStill("#today-chat-chat"),
		clickStill("#today-chat-agent"),
		clickStill(`#today-chat-people .tc-agent[data-agent='key-ada']`),
		backGone,
		chromedp.Poll(`document.querySelector('#today-chat-input').value==='Ada draft'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Reload(),
		chromedp.WaitVisible("#today-chat-card", chromedp.ByQuery),
		seeChat("Recent Ada hello"),
		backGone,
	)
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.roomPosts) != 0 || len(srv.roomCreates) != 0 || len(srv.dmPosts) != 0 {
		t.Fatalf("the way back must send nothing: posts=%v creates=%v dm=%v", srv.roomPosts, srv.roomCreates, srv.dmPosts)
	}
}
