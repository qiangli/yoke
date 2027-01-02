// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/meet"
)

const cvXssTitle = `<img src=x onerror="window.cvXss=1">Plan`

// conversationsFixture serves the conversation routes beside the mock
// chatmail server: two groups of the same people, a direct chat with Ada,
// a closed group and an ended direct chat with Dora.
type conversationsFixture struct {
	mu      sync.Mutex
	list    []meet.Conversation
	renames []string
	opens   []string
	reads   []string
	srv     *mockChatmailServer
}

func newConversationsFixture(srv *mockChatmailServer) *conversationsFixture {
	now := time.Now().UTC()
	ts := now.Add(-time.Hour).Format(time.RFC3339)
	for _, r := range []struct{ id, q, status string }{
		{"room-a", "Which release goes out first?", "open"},
		{"room-b", "Who reviews the budget?", "open"},
		{"room-c", "Old closed plan", "closed"},
	} {
		srv.rooms[r.id] = &mockRoomState{ID: r.id, Topic: "Ada and Biba", Human: "person",
			Participants: []string{"ada", "biba"}, ChatTo: []string{"ada", "biba"}, Status: r.status}
		srv.roomOrder = append(srv.roomOrder, r.id)
		srv.roomEvents[r.id] = []mockRoomEvent{
			{Speaker: "person", Kind: "human", To: "ada", AlsoTo: []string{"biba"}, Text: r.q, TS: ts},
			{Speaker: "ada", Kind: "turn", Text: "Answer in " + r.id, TS: ts},
		}
	}
	g := func(id, title string, m int, closed bool) meet.Conversation {
		return meet.Conversation{ID: "group:" + id, Kind: "group", Title: title, AutoTitle: title, Room: id,
			Recipients: []string{"ada", "biba"}, LastActivity: now.Add(-time.Duration(m) * time.Minute), Closed: closed}
	}
	return &conversationsFixture{srv: srv, list: []meet.Conversation{
		g("room-b", "Who reviews the budget?", 5, false),
		{ID: "direct:key-ada", Kind: "direct", Title: cvXssTitle, AutoTitle: cvXssTitle, AgentKey: "key-ada", Seat: "assistant",
			Recipients: []string{"Ada"}, LastActivity: now.Add(-10 * time.Minute)},
		g("room-a", "Which release goes out first?", 20, false),
		g("room-c", "Old closed plan", 300, true),
		{ID: "direct:key-dora", Kind: "direct", Title: "Dora's old question", AutoTitle: "Dora's old question", AgentKey: "key-dora",
			Seat: "member:dora", Recipients: []string{"Dora"}, LastActivity: now.Add(-600 * time.Minute), Closed: true},
	}}
}

func (f *conversationsFixture) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encode := func(code int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(v)
		}
		chatRead, chatWrite, denied, phone := true, true, false, false
		if f.srv != nil {
			f.srv.mu.Lock()
			chatRead, chatWrite = f.srv.rights(r)
			denied = f.srv.denies(r)
			phone = f.srv.isPhone(r)
			f.srv.mu.Unlock()
		}
		if strings.HasPrefix(r.URL.Path, "/api/today/conversations") && (denied || !chatRead || r.Method == http.MethodPost && r.URL.Path != "/api/today/conversations/read" && !chatWrite) {
			encode(403, map[string]any{"ok": false, "error": "Only the owner of this computer sees conversations here."})
			return
		}
		switch r.URL.Path {
		case "/api/today/conversations":
			f.mu.Lock()
			list := append([]meet.Conversation{}, f.list...)
			f.mu.Unlock()
			encode(200, map[string]any{"ok": true, "conversations": list, "chat_read": chatRead, "chat_write": chatWrite, "phone": phone})
		case "/api/today/conversations/open":
			id := r.URL.Query().Get("id")
			f.mu.Lock()
			f.opens = append(f.opens, id)
			var found *meet.Conversation
			for i := range f.list {
				if f.list[i].ID == id {
					c := f.list[i]
					found = &c
				}
			}
			f.mu.Unlock()
			if found == nil {
				encode(404, map[string]any{"ok": false, "error": "This conversation is not available."})
				return
			}
			body := map[string]any{"ok": true, "conversation": found}
			if found.Kind == "direct" {
				body["messages"] = []meet.ConversationMessage{
					{Role: "owner", Speaker: "You", Text: "Note for " + found.Recipients[0], TS: found.LastActivity.Add(-time.Minute)},
					{Role: "agent", Speaker: found.Recipients[0], Text: "<b>answer</b> from " + found.Recipients[0], TS: found.LastActivity},
				}
			}
			encode(200, body)
		case "/api/today/conversations/read":
			var body struct{ ID string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			defer f.mu.Unlock()
			f.reads = append(f.reads, body.ID)
			for i := range f.list {
				if f.list[i].ID == body.ID {
					f.list[i].Unread = false
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "conversation": f.list[i]})
					return
				}
			}
			encode(404, map[string]any{"ok": false, "error": "This conversation is not available."})
		case "/api/today/conversations/title":
			var body struct{ ID, Title string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			defer f.mu.Unlock()
			f.renames = append(f.renames, body.ID+"="+body.Title)
			for i := range f.list {
				if f.list[i].ID == body.ID {
					t := strings.Join(strings.Fields(body.Title), " ")
					if t == "" {
						t = f.list[i].AutoTitle
					}
					f.list[i].Title, f.list[i].Renamed = t, t != f.list[i].AutoTitle
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "conversation": f.list[i]})
					return
				}
			}
			encode(404, map[string]any{"ok": false, "error": "This conversation is not available."})
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func startConversationsDOM(t *testing.T) (string, context.Context, *mockChatmailServer, *conversationsFixture) {
	t.Helper()
	boardInTemp(t)
	srv := newMockChatmailServer()
	srv.seats = append(srv.seats, map[string]any{"id": "member:cai", "agent_key": "key-cai", "name": "cai", "nick": "Cai", "live": true})
	fix := newConversationsFixture(srv)
	feed := newFakeTodayFeed(t, "<p>Today feed</p>")
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "mb", Label: "Messages", Path: "/mb/", Available: true},
	}}, func(next http.Handler) http.Handler { return fix.wrap(srv.wrap(next)) })
	t.Cleanup(func() { assertNoJSErrors(t, t.Name(), errs()) })
	return base, ctx, srv, fix
}

// leavePage waits out a navigation a click started.
func leavePage() chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		time.Sleep(400 * time.Millisecond)
		return chromedp.WaitVisible("#today-chat-card", chromedp.ByQuery).Do(ctx)
	})
}

func atViewport(t *testing.T, ctx context.Context, w int64) {
	t.Helper()
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(w, 844), awaitRepaint()); err != nil {
		t.Fatal(err)
	}
}

// The rows as drawn: one per conversation, newest first, title as text,
// recipients below it, time at the right, Closed where closed, inside the
// width.
const cvRowsJS = `(()=>{
	const rows=[...document.querySelectorAll('#cv-list .cv-row')];
	return rows.map(r=>{
		const t=r.querySelector('.cv-title'),w=r.querySelector('.cv-who'),at=r.querySelector('.cv-at');
		const tr=t.getBoundingClientRect(),wr=w.getBoundingClientRect(),ar=at.getBoundingClientRect(),rr=r.getBoundingClientRect();
		return [r.dataset.conversation,t.textContent,w.textContent,!!r.querySelector('.cv-closed'),
			wr.top>=tr.bottom-1&&ar.left>=tr.left&&ar.right<=rr.right+1&&rr.right<=window.innerWidth+1&&!r.querySelector('img')].join('|');
	}).join('\n')+'\n'+(document.documentElement.scrollWidth<=window.innerWidth+1)+'|'+!!window.cvXss;
})()`

// A-265: Messages shows the same records; a row continues that exact chat;
// two groups of the same people are told apart; Posts keeps its links and
// filters. Phone and desktop.
func TestDOMMessageConversations(t *testing.T) {
	for _, width := range []int64{1280, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			base, ctx, srv, fix := startConversationsDOM(t)
			atViewport(t, ctx, width)
			want := strings.Join([]string{
				"group:room-b|Who reviews the budget?|ada, biba|false|true",
				"direct:key-ada|" + cvXssTitle + "|Ada|false|true",
				"group:room-a|Which release goes out first?|ada, biba|false|true",
				"group:room-c|Old closed plan|ada, biba|true|true",
				"direct:key-dora|Dora's old question|Dora|true|true",
			}, "\n") + "\ntrue|false"
			var rows string
			useChat(t, ctx,
				chromedp.Navigate(base+"/mb/"),
				chromedp.Poll(`document.querySelectorAll('#cv-list .cv-row').length===5`, nil, chromedp.WithPollingTimeout(5*time.Second)),
				chromedp.Poll(`document.querySelector('#tab-conversations').getAttribute('aria-selected')==='true'&&
					document.querySelector('#mb-posts').hidden&&!document.querySelector('#mb-conversations').hidden&&
					document.querySelector('#mb-tabs').firstElementChild.id==='tab-conversations'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
				chromedp.Evaluate(cvRowsJS, &rows),
			)
			if rows != want {
				t.Fatalf("rows:\n%s\nwant:\n%s", rows, want)
			}
			maybeCaptureChatmailShot(t, ctx, fmt.Sprintf("messages-conversations-%d.png", width))

			// Posts beside it: an old filtered link still opens Posts with
			// its filter, and the tab keeps its filters.
			useChat(t, ctx,
				chromedp.Navigate(base+"/mb/#q=release&unread=1"),
				chromedp.Poll(`document.querySelector('#tab-posts').getAttribute('aria-selected')==='true'&&!document.querySelector('#mb-posts').hidden&&
					document.querySelector('#f-q').value==='release'&&document.querySelector('#f-unread').checked&&document.querySelector('#mb-conversations').hidden`,
					nil, chromedp.WithPollingTimeout(5*time.Second)),
				clickStill("#tab-conversations"),
				chromedp.Poll(`!document.querySelector('#mb-conversations').hidden&&document.querySelectorAll('#cv-list .cv-row').length===5`, nil, chromedp.WithPollingTimeout(5*time.Second)),
			)

			// Rename: a local title, drawn as text, that survives a reload
			// and changes neither order nor ID; Cancel changes nothing.
			useChat(t, ctx,
				clickStill(`.cv-row[data-conversation="group:room-a"] .cv-rename`),
				chromedp.WaitVisible(`.cv-row[data-conversation="group:room-a"] .cv-edit input`, chromedp.ByQuery),
				chromedp.Click(`.cv-row[data-conversation="group:room-a"] .cv-edit .btn:not(.primary)`, chromedp.ByQuery),
				chromedp.Poll(`!document.querySelector('.cv-edit')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
				clickStill(`.cv-row[data-conversation="group:room-a"] .cv-rename`),
				chromedp.WaitVisible(`.cv-row[data-conversation="group:room-a"] .cv-edit input`, chromedp.ByQuery),
				chromedp.SetValue(`.cv-row[data-conversation="group:room-a"] .cv-edit input`, "Release <b>plan</b>", chromedp.ByQuery),
				chromedp.Click(`.cv-row[data-conversation="group:room-a"] .cv-edit .btn.primary`, chromedp.ByQuery),
				chromedp.Poll(`!document.querySelector('.cv-edit')&&document.querySelector('.cv-row[data-conversation="group:room-a"] .cv-title').textContent==='Release <b>plan</b>'`,
					nil, chromedp.WithPollingTimeout(5*time.Second)),
				chromedp.Reload(),
				chromedp.Poll(`[...document.querySelectorAll('#cv-list .cv-row')].map(r=>r.dataset.conversation).join(',')==='group:room-b,direct:key-ada,group:room-a,group:room-c,direct:key-dora'&&
					document.querySelector('.cv-row[data-conversation="group:room-a"] .cv-title').textContent==='Release <b>plan</b>'&&
					!document.querySelector('#cv-list b')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
			)
			maybeCaptureChatmailShot(t, ctx, fmt.Sprintf("messages-renamed-%d.png", width))
			fix.mu.Lock()
			renames := strings.Join(fix.renames, ",")
			fix.mu.Unlock()
			if renames != "group:room-a=Release <b>plan</b>" {
				t.Fatalf("renames = %q", renames)
			}
			// The renamed group opens in Today and its way back carries the
			// local title, also after a reload of Today and on a second tap
			// after going back; the picker names it by that title too, and
			// the other group of the same people keeps its own.
			const backRenamed = `!document.querySelector('#today-chat-back').hidden&&document.querySelector('#today-chat-back-title').textContent==='Release <b>plan</b>'`
			useChat(t, ctx,
				clickStill(`.cv-row[data-conversation="group:room-a"] .cv-open`), leavePage(),
				chromedp.Poll(`document.querySelector('#today-chat-list')?.innerText.includes('Answer in room-a')`, nil, chromedp.WithPollingTimeout(8*time.Second)),
				chromedp.Reload(),
				chromedp.Poll(`document.querySelector('#today-chat-list')?.innerText.includes('Answer in room-a')`, nil, chromedp.WithPollingTimeout(8*time.Second)),
				chromedp.Poll(`document.querySelector('.tc-room-row[data-room="room-a"] .tc-room-title')?.textContent==='Release <b>plan</b>'&&
					document.querySelector('.tc-room-row[data-room="room-b"] .tc-room-title')?.textContent!=='Release <b>plan</b>'&&!document.querySelector('.tc-room-row b')`,
					nil, chromedp.WithPollingTimeout(5*time.Second)),
				clickStill(`#today-chat-recipients .tc-rcpt-summary button.tc-chip-name[data-member="biba"]`),
				chromedp.Poll(backRenamed, nil, chromedp.WithPollingTimeout(5*time.Second)),
				clickStill(`#today-chat-back-button`),
				chromedp.Poll(`document.querySelector('#today-chat-back').hidden&&document.querySelector('#today-chat-list')?.innerText.includes('Answer in room-a')`,
					nil, chromedp.WithPollingTimeout(5*time.Second)),
				clickStill(`#today-chat-recipients .tc-rcpt-summary button.tc-chip-name[data-member="ada"]`),
				chromedp.Poll(backRenamed, nil, chromedp.WithPollingTimeout(5*time.Second)),
				chromedp.Navigate(base+"/mb/"),
				chromedp.Poll(`document.querySelectorAll('#cv-list .cv-row').length===5`, nil, chromedp.WithPollingTimeout(5*time.Second)),
			)

			// The second group continues in Today, in that exact room.
			useChat(t, ctx,
				clickStill(`.cv-row[data-conversation="group:room-b"] .cv-open`), leavePage(),
				chromedp.Poll(`location.pathname==='/today/'&&!location.search.includes('conversation')&&
					document.querySelector('#today-chat-title')?.textContent==='Conversation'&&
					document.querySelector('#today-chat-list')?.innerText.includes('Answer in room-b')&&
					!document.querySelector('#today-chat-list')?.innerText.includes('Answer in room-a')&&
					!document.querySelector('#today-chat-form').hidden`, nil, chromedp.WithPollingTimeout(8*time.Second)),
			)
			focusChatCardAtViewport(t, ctx, width, 844)
			maybeCaptureChatmailShot(t, ctx, fmt.Sprintf("messages-open-group-%d.png", width))
			// The direct chat continues with Ada.
			useChat(t, ctx,
				chromedp.Navigate(base+"/mb/"),
				clickStill(`.cv-row[data-conversation="direct:key-ada"] .cv-open`), leavePage(),
				chromedp.Poll(`location.pathname==='/today/'&&document.querySelector('#today-chat-title')?.textContent==='Ada'&&
					document.body.innerText.includes('Recent Ada hello')`, nil, chromedp.WithPollingTimeout(8*time.Second)),
			)
			srv.mu.Lock()
			posts, creates, dm := len(srv.roomPosts), len(srv.roomCreates), len(srv.dmPosts)
			srv.mu.Unlock()
			fix.mu.Lock()
			opens := strings.Join(fix.opens, ",")
			fix.mu.Unlock()
			if posts+creates+dm != 0 || opens != "group:room-a,group:room-b,direct:key-ada" {
				t.Fatalf("opening sent something or skipped the check: posts=%d creates=%d dm=%d opens=%s", posts, creates, dm, opens)
			}
		})
	}
}

// A-266: closed conversations stay listed and readable, without a
// composer; opening one starts nothing and reopens nothing. An abandoned
// group is ended too: it reads the same, and keeps its own status.
func TestDOMClosedConversation(t *testing.T) {
	for _, status := range []string{"closed", "abandoned"} {
		for _, width := range []int64{1280, 390} {
			t.Run(fmt.Sprint(status, "/", width), func(t *testing.T) {
				base, ctx, srv, _ := startConversationsDOM(t)
				srv.mu.Lock()
				srv.rooms["room-c"].Status = status
				srv.mu.Unlock()
				atViewport(t, ctx, width)
				if status == "closed" {
					useChat(t, ctx,
						chromedp.Navigate(base+"/mb/"),
						clickStill(`.cv-row[data-conversation="direct:key-dora"] .cv-open`),
						chromedp.Poll(`(()=>{const b=document.querySelector('#cv-read');
							return !!b&&!b.hidden&&document.querySelector('#cv-list').hidden&&
								b.querySelector('h2').textContent==="Dora's old question"&&b.querySelector('.cv-closed')?.textContent==='Closed'&&
								b.innerText.includes('Note for Dora')&&b.innerText.includes('<b>answer</b> from Dora')&&!b.querySelector('b')&&
								!b.querySelector('textarea,input,form')&&!document.querySelector('#mb-composer').offsetParent&&
								b.getBoundingClientRect().right<=window.innerWidth+1})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
					)
					maybeCaptureChatmailShot(t, ctx, fmt.Sprintf("messages-closed-direct-%d.png", width))
				}
				const readOnly = `location.pathname==='/today/'&&document.querySelector('#today-chat-list')?.innerText.includes('Answer in room-c')&&
					document.querySelector('#today-chat-agent .tc-state')?.textContent==='closed'&&document.querySelector('#today-chat-form').hidden&&
					document.querySelector('#today-chat-send').disabled&&!document.querySelector('.tc-room-row[data-room="room-c"]')`
				// A send forced past the hidden form and a reload change nothing.
				const forceSend = `(()=>{const i=document.querySelector('#today-chat-input');i.value='Still there?';
					document.querySelector('#today-chat-form').requestSubmit();return true})()`
				var sent bool
				useChat(t, ctx,
					chromedp.Navigate(base+"/mb/"),
					clickStill(`.cv-row[data-conversation="group:room-c"] .cv-open`), leavePage(),
					chromedp.Poll(readOnly, nil, chromedp.WithPollingTimeout(8*time.Second)),
					chromedp.Evaluate(forceSend, &sent),
					chromedp.Reload(),
					chromedp.Sleep(1500*time.Millisecond),
				)
				var restored bool
				useChat(t, ctx, chromedp.Evaluate(`!!document.querySelector('#today-chat-list')?.innerText.includes('Answer in room-c')`, &restored))
				if restored {
					useChat(t, ctx, chromedp.Poll(readOnly, nil, chromedp.WithPollingTimeout(8*time.Second)))
				}
				if status == "closed" {
					useChat(t, ctx,
						chromedp.Navigate(base+"/mb/"),
						clickStill(`.cv-row[data-conversation="group:room-c"] .cv-open`), leavePage(),
						chromedp.Poll(readOnly, nil, chromedp.WithPollingTimeout(8*time.Second)),
					)
					focusChatCardAtViewport(t, ctx, width, 844)
					maybeCaptureChatmailShot(t, ctx, fmt.Sprintf("messages-closed-group-%d.png", width))
				}
				srv.mu.Lock()
				defer srv.mu.Unlock()
				if len(srv.roomPosts)+len(srv.roomCreates)+len(srv.dmPosts) != 0 || srv.rooms["room-c"].Status != status || len(srv.roomEvents["room-c"]) != 2 {
					t.Fatalf("an ended (%s) conversation started, wrote or reopened something: %v %v %v, status %s", status, srv.roomPosts, srv.roomCreates, srv.dmPosts, srv.rooms["room-c"].Status)
				}
			})
		}
	}
}
