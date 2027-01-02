// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// A-274, decided by Rilke: an unknown or ambiguous @name stays plain text
// and the To line answers; before sending the page says so in one quiet
// line with who gets the message. It never blocks sending. A known name and
// an e-mail address give no line. New group and an open group alike.
func TestDOMRoomMentionNote(t *testing.T) {
	srv := newMockChatmailServer()
	srv.onPost = func(s *mockChatmailServer, room *mockRoomState, ev mockRoomEvent) {
		s.pushEvent(room.ID, mockRoomEvent{Speaker: "ada", Kind: "turn", Text: "Ada saw: " + ev.Text, TS: time.Now().UTC().Format(time.RFC3339)})
	}
	_, ctx := startRoomDOM(t, srv)
	write := func(text string) chromedp.Action {
		b, _ := json.Marshal(text)
		return chromedp.Evaluate(`(()=>{const i=document.querySelector('#today-chat-input');i.value=`+string(b)+`;i.dispatchEvent(new Event('input',{bubbles:true}));return true})()`, nil)
	}
	note := func(want string) chromedp.Action {
		b, _ := json.Marshal(want)
		if want == "" {
			return chromedp.Poll(`document.querySelector('#today-chat-mention')?.hidden===true&&!document.querySelector('#today-chat-mention').textContent`, nil, chromedp.WithPollingTimeout(3*time.Second))
		}
		// Visible, one line of text above the composer, inside the card.
		return chromedp.Poll(`(()=>{const n=document.querySelector('#today-chat-mention'),f=document.querySelector('#today-chat-form');
			if(!n||n.hidden||n.textContent!==`+string(b)+`)return false;
			const r=n.getBoundingClientRect(),fr=f.getBoundingClientRect();
			return r.height>0&&r.bottom<=fr.top+1&&r.right<=window.innerWidth+1&&!document.querySelector('#today-chat-send').disabled})()`, nil, chromedp.WithPollingTimeout(3*time.Second))
	}
	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "biba"),
		write("Check @Xyz status"), note("No one here is called @Xyz. It goes to Ada and Biba."),
		write("Check @biba and @xyz and @XYZ"), note("No one here is called @xyz. It goes to Biba."),
		write("Mail ada@example.com and @ada"), note(""),
		write("Check @Xyz status"), note("No one here is called @Xyz. It goes to Ada and Biba."),
		clickStill("#today-chat-send"),
		seeChat("Ada saw: Check @Xyz status"),
		note(""),
		write("Thanks @Ghost, @Nobody."), note("No one here is called @Ghost or @Nobody. It goes to Ada and Biba."),
		write("Thanks all"), note(""),
	)
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.roomPosts) != 1 || srv.roomPosts[0].Text != "Check @Xyz status" {
		t.Fatalf("the message with an unknown @name must be sent as written: %+v", srv.roomPosts)
	}
}
