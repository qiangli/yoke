// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/gorilla/websocket"
	"github.com/qiangli/yoke/pkg/webconsole/artifact"
)

type mockRoomState struct {
	ID           string   `json:"id"`
	Topic        string   `json:"topic"`
	Human        string   `json:"human"`
	Participants []string `json:"participants"`
	ChatTo       []string `json:"chat_to"`
	ChatCc       []string `json:"chat_cc"`
	Status       string   `json:"status"`
}

type mockRoomEvent struct {
	ID      string   `json:"id,omitempty"`
	ReplyTo string   `json:"reply_to,omitempty"`
	Speaker string   `json:"speaker"`
	Role    string   `json:"role,omitempty"`
	Kind    string   `json:"kind"`
	To      string   `json:"to,omitempty"`
	AlsoTo  []string `json:"also_to,omitempty"`
	Text    string   `json:"text"`
	TS      string   `json:"ts,omitempty"`
	Status  string   `json:"status,omitempty"`
}

type mockRoomCreateReq struct {
	Topic  string   `json:"topic"`
	ChatTo []string `json:"chat_to"`
	ChatCc []string `json:"chat_cc"`
}

type mockRoomPostReq struct {
	Text string `json:"text"`
}

type mockChatmailServer struct {
	mu           sync.Mutex
	phone        bool
	canTerminal  bool
	needTermPerm bool
	members      []map[string]any
	seats        []map[string]any
	dmMessages   []map[string]any
	dmPosts      []map[string]any
	roomCreates  []mockRoomCreateReq
	roomPosts    []struct{ RoomID, Text string }
	rooms        map[string]*mockRoomState
	roomOrder    []string
	roomEvents   map[string][]mockRoomEvent
	subs         map[string]map[*websocket.Conn]struct{}
	roomListHits int
	onPost       func(s *mockChatmailServer, room *mockRoomState, ev mockRoomEvent)
	// The paired-phone fixture (A-267, A-268): the chat rights the server
	// reports to a phone, a phone told apart from the owner's computer by
	// its User-Agent (phoneUA), and a removed pairing (revoked) that
	// refuses the phone everything and ends its open room streams.
	phoneRead, phoneWrite bool
	phoneUA               bool
	phoneDenyTeam         bool
	revoked               bool
	phoneConns            map[*websocket.Conn]struct{}
	phoneObserves         int
}

// isPhone: call with m.mu held.
func (m *mockChatmailServer) isPhone(r *http.Request) bool {
	return m.phone || m.phoneUA && strings.Contains(r.UserAgent(), "PairedPhone")
}

// denies: a removed phone gets nothing on the chat routes. Call with m.mu held.
func (m *mockChatmailServer) denies(r *http.Request) bool {
	return m.revoked && m.isPhone(r) && (strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/meet/"))
}

// rights: chat_read and chat_write as the server tells the page. Call with m.mu held.
func (m *mockChatmailServer) rights(r *http.Request) (bool, bool) {
	if !m.isPhone(r) {
		return true, true
	}
	return m.phoneRead, m.phoneRead && m.phoneWrite
}

// revoke removes the phone: its open room streams end now.
func (m *mockChatmailServer) revoke() {
	m.mu.Lock()
	m.revoked = true
	conns := m.phoneConns
	m.phoneConns = nil
	m.mu.Unlock()
	for c := range conns {
		_ = c.Close()
	}
}

func newMockChatmailServer() *mockChatmailServer {
	now := time.Now().UTC()
	return &mockChatmailServer{
		members: []map[string]any{
			{"agent_key": "key-ada", "name": "ada", "nick": "Ada"},
			{"agent_key": "key-biba", "name": "biba", "nick": "Biba"},
			{"agent_key": "key-cai", "name": "cai", "nick": "Cai"},
			{"agent_key": "key-dora", "name": "dora", "nick": "Dora"},
		},
		seats: []map[string]any{
			{"id": "assistant", "agent_key": "key-ada", "name": "ada", "nick": "Ada", "live": true},
			{"id": "manager:11", "agent_key": "key-biba", "name": "biba", "nick": "Biba", "live": true, "task": "Release"},
		},
		dmMessages: []map[string]any{
			{"role": "assistant", "seat": "assistant", "agent_key": "key-ada", "text": "Recent Ada hello", "ts": now.Add(-2 * time.Hour).Format(time.RFC3339)},
		},
		rooms:      map[string]*mockRoomState{},
		roomEvents: map[string][]mockRoomEvent{},
		subs:       map[string]map[*websocket.Conn]struct{}{},
	}
}

func (m *mockChatmailServer) pushEvent(roomID string, ev mockRoomEvent) {
	m.mu.Lock()
	m.roomEvents[roomID] = append(m.roomEvents[roomID], ev)
	conns := make([]*websocket.Conn, 0, len(m.subs[roomID]))
	for c := range m.subs[roomID] {
		conns = append(conns, c)
	}
	m.mu.Unlock()
	frame := map[string]any{"kind": "event", "data": ev}
	for _, c := range conns {
		_ = c.WriteJSON(frame)
	}
}

func (m *mockChatmailServer) waitSub(t *testing.T, roomID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		n := len(m.subs[roomID])
		m.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("no observer connected for %s", roomID)
}

var mockWSUpgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

func (m *mockChatmailServer) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encode := func(v any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v)
		}
		m.mu.Lock()
		denied := m.denies(r)
		m.mu.Unlock()
		if denied {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "This phone is no longer paired."})
			return
		}
		switch {
		case r.URL.Path == "/api/team":
			m.mu.Lock()
			denyTeam := m.phoneDenyTeam && m.isPhone(r)
			members := m.members
			m.mu.Unlock()
			if denyTeam {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "Team permission is required."})
				return
			}
			encode(map[string]any{"members": members})
			return
		case r.URL.Path == "/api/today/chat/messages":
			if r.Method == http.MethodPost {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				m.mu.Lock()
				m.dmPosts = append(m.dmPosts, body)
				text, _ := body["text"].(string)
				seat, _ := body["seat"].(string)
				m.dmMessages = append(m.dmMessages, map[string]any{
					"role": "owner", "seat": seat, "agent_key": "key-ada", "text": text,
					"ts": time.Now().UTC().Format(time.RFC3339),
				})
				m.mu.Unlock()
				encode(map[string]any{"ok": true, "id": "dm-1", "status": "sent"})
				return
			}
			m.mu.Lock()
			phone := m.isPhone(r)
			chatRead, chatWrite := m.rights(r)
			resp := map[string]any{
				"phone":          phone,
				"can_start":      !phone,
				"chat_read":      chatRead,
				"chat_write":     chatWrite,
				"can_terminal":   m.canTerminal,
				"assistant_name": "Ada",
				"seats":          m.seats,
				"messages":       m.dmMessages,
			}
			if m.needTermPerm {
				resp["terminal_needs_permission"] = true
			}
			m.mu.Unlock()
			encode(resp)
			return
		case r.URL.Path == "/meet/api/rooms" && r.Method == http.MethodGet:
			m.mu.Lock()
			m.roomListHits++
			out := make([]*mockRoomState, 0, len(m.roomOrder))
			for _, id := range m.roomOrder {
				out = append(out, m.rooms[id])
			}
			m.mu.Unlock()
			encode(out)
			return
		case r.URL.Path == "/meet/api/rooms" && r.Method == http.MethodPost:
			var req mockRoomCreateReq
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, `{"error":"bad json"}`, http.StatusBadRequest)
				return
			}
			m.mu.Lock()
			m.roomCreates = append(m.roomCreates, req)
			id := fmt.Sprintf("room-%d", len(m.roomCreates))
			parts := append(append([]string{}, req.ChatTo...), req.ChatCc...)
			st := &mockRoomState{
				ID:           id,
				Topic:        req.Topic,
				Human:        "person",
				Participants: parts,
				ChatTo:       append([]string{}, req.ChatTo...),
				ChatCc:       append([]string{}, req.ChatCc...),
				Status:       "open",
			}
			m.rooms[id] = st
			m.roomOrder = append(m.roomOrder, id)
			m.mu.Unlock()
			encode(st)
			return
		case strings.HasPrefix(r.URL.Path, "/meet/api/rooms/") && strings.HasSuffix(r.URL.Path, "/post") && r.Method == http.MethodPost:
			roomID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/meet/api/rooms/"), "/post")
			var req mockRoomPostReq
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, `{"error":"bad json"}`, http.StatusBadRequest)
				return
			}
			m.mu.Lock()
			st, ok := m.rooms[roomID]
			if !ok {
				m.mu.Unlock()
				http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
				return
			}
			m.roomPosts = append(m.roomPosts, struct{ RoomID, Text string }{roomID, req.Text})
			var to string
			var alsoTo []string
			if len(st.ChatTo) > 0 {
				to = st.ChatTo[0]
				if len(st.ChatTo) > 1 {
					alsoTo = append([]string{}, st.ChatTo[1:]...)
				}
			}
			ev := mockRoomEvent{
				ID:      fmt.Sprintf("m-%d", len(m.roomPosts)),
				Speaker: st.Human,
				Kind:    "human",
				To:      to,
				AlsoTo:  alsoTo,
				Text:    req.Text,
				TS:      time.Now().UTC().Format(time.RFC3339),
			}
			m.roomEvents[roomID] = append(m.roomEvents[roomID], ev)
			onPost := m.onPost
			roomCopy := *st
			m.mu.Unlock()
			encode(ev)
			if onPost != nil {
				go onPost(m, &roomCopy, ev)
			}
			return
		case strings.HasPrefix(r.URL.Path, "/meet/api/rooms/") && r.Method == http.MethodGet:
			roomID := strings.TrimPrefix(r.URL.Path, "/meet/api/rooms/")
			m.mu.Lock()
			st, ok := m.rooms[roomID]
			m.mu.Unlock()
			if !ok {
				http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
				return
			}
			encode(map[string]any{"state": st})
			return
		case r.URL.Path == "/meet/observe":
			roomID := r.URL.Query().Get("room")
			m.mu.Lock()
			st, ok := m.rooms[roomID]
			history := append([]mockRoomEvent{}, m.roomEvents[roomID]...)
			m.mu.Unlock()
			if !ok {
				http.Error(w, "no such room", http.StatusNotFound)
				return
			}
			conn, err := mockWSUpgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			m.mu.Lock()
			if m.isPhone(r) {
				m.phoneObserves++
				if m.phoneConns == nil {
					m.phoneConns = map[*websocket.Conn]struct{}{}
				}
				m.phoneConns[conn] = struct{}{}
			}
			m.mu.Unlock()
			if conn.WriteJSON(map[string]any{"kind": "info", "data": st}) != nil {
				return
			}
			for _, ev := range history {
				if conn.WriteJSON(map[string]any{"kind": "event", "data": ev}) != nil {
					return
				}
			}
			if conn.WriteJSON(map[string]any{"kind": "history-end", "note": fmt.Sprintf("%d event(s) of history", len(history))}) != nil {
				return
			}
			sent := len(history)
			for {
				m.mu.Lock()
				if len(m.roomEvents[roomID]) == sent {
					if m.subs[roomID] == nil {
						m.subs[roomID] = map[*websocket.Conn]struct{}{}
					}
					m.subs[roomID][conn] = struct{}{}
					m.mu.Unlock()
					break
				}
				extra := append([]mockRoomEvent{}, m.roomEvents[roomID][sent:]...)
				sent += len(extra)
				m.mu.Unlock()
				for _, ev := range extra {
					if conn.WriteJSON(map[string]any{"kind": "event", "data": ev}) != nil {
						return
					}
				}
			}
			defer func() {
				m.mu.Lock()
				delete(m.subs[roomID], conn)
				m.mu.Unlock()
			}()
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func startRoomDOM(t *testing.T, srv *mockChatmailServer) (string, context.Context) {
	t.Helper()
	base, ctx, errs := todayDOMEnv(t, "<p>Today feed</p>", srv.wrap)
	t.Cleanup(func() { assertNoJSErrors(t, t.Name(), errs()) })
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(1280, 844),
		chromedp.Navigate(base+"/today/"),
		chromedp.WaitVisible("#today-chat-card", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	return base, ctx
}

func selectOption(sel, val string) chromedp.Action {
	sb, _ := json.Marshal(sel)
	vb, _ := json.Marshal(val)
	return chromedp.Evaluate(`(()=>{const s=document.querySelector(`+string(sb)+`);if(!s)throw new Error('missing '+`+string(sb)+`);s.value=`+string(vb)+`;s.dispatchEvent(new Event('change',{bubbles:true}))})()`, nil)
}

func awaitRepaint() chromedp.Action {
	return chromedp.Evaluate(
		`new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`,
		nil,
		func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) },
	)
}

// focusChatCardAtViewport changes viewport size, waits for layout to settle,
// scrolls #today-chat-card into view, and waits for repaint before any bounds
// check or screenshot capture.
func focusChatCardAtViewport(t *testing.T, ctx context.Context, w, h int64) {
	t.Helper()
	wantStack := w <= 900
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(w, h),
		chromedp.Poll(fmt.Sprintf(`(()=>{const l=document.querySelector('#today-layout');return window.innerWidth===%d&&(!l||l.classList.contains('tc-stack')===%t)})()`, w, wantStack), nil, chromedp.WithPollingTimeout(5*time.Second)),
		awaitRepaint(),
		chromedp.Evaluate(`document.querySelector('#today-chat-card')?.scrollIntoView({block:'start',inline:'nearest'})`, nil),
		awaitRepaint(),
		layoutStill("#today-chat-card"),
		chromedp.Evaluate(`document.querySelector('#today-chat-card')?.scrollIntoView({block:'start',inline:'nearest'})`, nil),
		awaitRepaint(),
	); err != nil {
		t.Fatalf("viewport %dx%d focus/repaint: %v", w, h, err)
	}
}

const chatmailShotsNote = `# Synthetic fixture screenshots (shots-page2)

All names (Ada, Biba, Cai), messages, and status notes in these 1280x844 and
390x844 captures are made-up test fixture data rendered by today_room_dom_test.go.
No real users, live sessions, or personal conversations are shown.
`

func maybeCaptureChatmailShot(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	dir := os.Getenv("CHATMAIL_SHOTS_DIR")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	notePath := filepath.Join(dir, "README.md")
	if _, err := os.Stat(notePath); os.IsNotExist(err) {
		if err := os.WriteFile(notePath, []byte(chatmailShotsNote), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var png []byte
	if err := chromedp.Run(ctx, chromedp.CaptureScreenshot(&png)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), png, 0o644); err != nil {
		t.Fatal(err)
	}
}

// assertChatCardChromeAndBounds verifies card viewport fit, no horizontal
// overflow, title-to-state spacing (including narrow phones), history control
// presence in existing conversations only (never in fresh unsent groups), and
// absence of banned labels (Readers, Local room, Messages, /mb/, room/new room in title).
func assertChatCardChromeAndBounds(t *testing.T, ctx context.Context, label string, inConversation, expectHistory bool) {
	t.Helper()
	var problem string
	useChat(t, ctx, chromedp.Evaluate(fmt.Sprintf(`(()=>{
		const bad=[];
		const card=document.querySelector('#today-chat-card');
		const list=document.querySelector('#today-chat-list');
		const form=document.querySelector('#today-chat-form');
		const send=document.querySelector('#today-chat-send');
		const title=document.querySelector('#today-chat-title');
		const state=document.querySelector('#today-chat-agent .tc-state');
		const agentBtn=document.querySelector('#today-chat-agent');
		const newBtn=document.querySelector('#today-chat-new-message');
		const hist=document.querySelector('#today-chat-history');
		const msgBtn=document.querySelector('#today-chat-history button.tc-messages-link');
		if(!card||!list||!form||!send||!title||!agentBtn)return 'missing core chat elements';
		const cr=card.getBoundingClientRect(),lr=list.getBoundingClientRect(),fr=form.getBoundingClientRect(),sr=send.getBoundingClientRect();
		if(cr.top<-1||cr.bottom>window.innerHeight+1||cr.left<0||cr.right>window.innerWidth+1)
			bad.push('card out of viewport '+JSON.stringify([cr.top,cr.bottom,window.innerHeight,cr.left,cr.right,window.innerWidth]));
		if(document.documentElement.scrollWidth>window.innerWidth+1)
			bad.push('page horizontal overflow '+document.documentElement.scrollWidth+'>'+window.innerWidth);
		if(list.scrollWidth>list.clientWidth+1)
			bad.push('list horizontal overflow '+list.scrollWidth+'>'+list.clientWidth);
		if(fr.top<lr.bottom-1||fr.bottom>cr.bottom+1||sr.right>fr.right+1)
			bad.push('form/send bounds '+JSON.stringify([lr.bottom,fr.top,fr.bottom,cr.bottom]));
		if(state){
			const tr=title.getBoundingClientRect(),str=state.getBoundingClientRect();
			if(Math.abs(str.top-tr.top)<tr.height*0.75 && str.left-tr.right<4)
				bad.push('title-state gap too small: '+(str.left-tr.right));
		}
		if(document.querySelector('#today-chat-readers')||card.innerText.includes('Readers:'))
			bad.push('Readers line still present');
		if(document.querySelector('#today-chat-cc-toggle')||document.querySelector('#today-chat-new-room'))
			bad.push('legacy + To / Cc or New room button present');
		if(!newBtn||newBtn.hidden||newBtn.textContent.trim()!==''||!newBtn.querySelector('svg')||newBtn.getAttribute('aria-label')!=='New message'||newBtn.title!=='Write to several agents')
			bad.push('New message button missing icon, accessible name, or title');
		if(window.innerWidth<=640){
			const nbr=newBtn.getBoundingClientRect();
			if(nbr.width<44-0.5||nbr.height<44-0.5)
				bad.push('New message button <44x44 on phone: '+nbr.width+'x'+nbr.height);
		}
		if(document.querySelector('#today-chat-history a[href="/mb/"]')||document.querySelector('#today-chat-history a.tc-messages-link'))
			bad.push('/mb/ or anchor Messages link present');
		if((hist?.textContent||'').includes('Local room'))
			bad.push('Local room label still present');
		if((hist?.textContent||'').includes('Messages'))
			bad.push('Messages label still present');
		if(%t){
			if(!hist||hist.hidden||!msgBtn||!msgBtn.offsetWidth||msgBtn.textContent!=='Earlier messages')
				bad.push('Earlier messages button missing');
		}else{
			if(hist&&!hist.hidden)
				bad.push('history bar visible without older messages');
			if(hist&&hist.childNodes.length>0)
				bad.push('history bar not empty without older messages');
			if(document.querySelector('#today-chat-history .tc-messages-link'))
				bad.push('Earlier messages control present without older messages');
		}
		if(%t){
			const headText=(agentBtn.textContent||'').toLowerCase();
			if(/\broom\b/.test(headText))bad.push('room word in title button: '+agentBtn.textContent);
			for(const n of ['ada','biba','cai','dora']){
				if(headText.includes(n))bad.push('repeated name in title: '+n);
			}
		}
		return bad.join('; ');
	})()`, expectHistory, inConversation), &problem))
	if problem != "" {
		t.Fatalf("%s: %s", label, problem)
	}
}

// A-235: One name in To with no Cc is the existing 1:1 chat of that seat, not
// a room: last 24 hours in front, a 25h-old line absent normally, visible in
// place after clicking Earlier messages, hidden again on return, compose, and
// switch to a room, while keeping 2h-old lines, missing timestamps, and private
// drafts; room Earlier messages shows only that room's own earlier lines.
func TestTodayChatSingleToReusesDirectChat(t *testing.T) {
	srv := newMockChatmailServer()
	now := time.Now().UTC()
	srv.dmMessages = []map[string]any{
		{"role": "assistant", "seat": "assistant", "agent_key": "key-ada", "text": "OLD_25H_DM_LINE", "ts": now.Add(-25 * time.Hour).Format(time.RFC3339)},
		{"role": "assistant", "seat": "assistant", "agent_key": "key-ada", "text": "MISSING_TS_DM_LINE"},
		{"role": "assistant", "seat": "assistant", "agent_key": "key-ada", "text": "RECENT_2H_DM_LINE", "ts": now.Add(-2 * time.Hour).Format(time.RFC3339)},
	}
	srv.rooms["room-existing"] = &mockRoomState{
		ID:           "room-existing",
		Topic:        "Ada and Biba",
		Human:        "person",
		Participants: []string{"ada", "biba"},
		ChatTo:       []string{"ada", "biba"},
		Status:       "open",
	}
	srv.rooms["room-recent-only"] = &mockRoomState{
		ID:           "room-recent-only",
		Topic:        "Ada and Cai",
		Human:        "person",
		Participants: []string{"ada", "cai"},
		ChatTo:       []string{"ada", "cai"},
		Status:       "open",
	}
	srv.roomOrder = []string{"room-existing", "room-recent-only"}
	srv.roomEvents["room-existing"] = []mockRoomEvent{
		{Speaker: "ada", Kind: "turn", Text: "ROOM_OLD_25H_LINE", TS: now.Add(-25 * time.Hour).Format(time.RFC3339)},
		{Speaker: "biba", Kind: "turn", Text: "ROOM_RECENT_2H_LINE", TS: now.Add(-2 * time.Hour).Format(time.RFC3339)},
	}
	srv.roomEvents["room-recent-only"] = []mockRoomEvent{
		{Speaker: "cai", Kind: "turn", Text: "ROOM_ONLY_RECENT_LINE", TS: now.Add(-2 * time.Hour).Format(time.RFC3339)},
	}
	_, ctx := startRoomDOM(t, srv)

	// Default 24h view hides 25h line, keeps 2h and missing-timestamp lines, and offers in-place Earlier messages toggle (not /mb/ or Messages).
	useChat(t, ctx,
		seeChat("RECENT_2H_DM_LINE"),
		seeChat("MISSING_TS_DM_LINE"),
		chromedp.Poll(`!document.body.innerText.includes('OLD_25H_DM_LINE')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Poll(`(()=>{const b=document.querySelector('#today-chat-history button.tc-messages-link');const h=document.querySelector('#today-chat-history')?.textContent||'';return !!b&&b.textContent==='Earlier messages'&&!document.querySelector('#today-chat-history a[href="/mb/"]')&&h.includes('Showing last 24 hours')&&!h.includes('Local room')&&!h.includes('Messages')})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		typeChat("Direct ping"),
		clickStill("#today-chat-history .tc-messages-link"),
		seeChat("OLD_25H_DM_LINE"),
		seeChat("RECENT_2H_DM_LINE"),
		seeChat("MISSING_TS_DM_LINE"),
		chromedp.Poll(`(()=>{const b=document.querySelector('#today-chat-history button.tc-messages-link');return !!b&&b.textContent==='Back to last 24 hours'&&document.querySelector('#today-chat-input')?.value==='Direct ping'&&location.pathname==='/today/'&&!location.search&&!location.hash})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		// Return to last 24h hides the 25h line again and preserves the private draft.
		clickStill("#today-chat-history .tc-messages-link"),
		chromedp.Poll(`!document.body.innerText.includes('OLD_25H_DM_LINE')&&document.querySelector('#today-chat-input')?.value==='Direct ping'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		seeChat("RECENT_2H_DM_LINE"),
		seeChat("MISSING_TS_DM_LINE"),
	)

	// Opening Earlier messages then switching to a room hides the direct 25h line,
	// room Earlier messages shows only that room's earlier lines (never direct chat),
	// and returning to direct chat keeps direct older view cleared.
	useChat(t, ctx,
		clickStill("#today-chat-history .tc-messages-link"),
		seeChat("OLD_25H_DM_LINE"),
		clickStill("#today-chat-agent"),
		clickStill(".tc-room-row"),
		seeChat("ROOM_RECENT_2H_LINE"),
		chromedp.Poll(`(()=>{const b=document.querySelector('#today-chat-history button.tc-messages-link');const h=document.querySelector('#today-chat-history')?.textContent||'';const t=document.body.innerText;const sum=document.querySelector('#today-chat-recipients .tc-rcpt-summary')?.textContent||'';return !!b&&b.textContent==='Earlier messages'&&!document.querySelector('#today-chat-history a[href="/mb/"]')&&h.includes('Showing last 24 hours')&&!h.includes('Local room')&&!h.includes('Messages')&&sum==='Ada, Biba'&&document.querySelector('#today-chat-title')?.textContent==='Conversation'&&!document.querySelector('#today-chat-readers')&&!t.includes('OLD_25H_DM_LINE')&&!t.includes('ROOM_OLD_25H_LINE')})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-history .tc-messages-link"),
		seeChat("ROOM_OLD_25H_LINE"),
		chromedp.Poll(`(()=>{const b=document.querySelector('#today-chat-history button.tc-messages-link');return !!b&&b.textContent==='Back to last 24 hours'&&!document.body.innerText.includes('OLD_25H_DM_LINE')})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-history .tc-messages-link"),
		chromedp.Poll(`!document.body.innerText.includes('ROOM_OLD_25H_LINE')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	// An existing group without older messages hides and empties the Earlier messages bar.
	useChat(t, ctx,
		clickStill("#today-chat-agent"),
		clickStill(".tc-room-row[data-room='room-recent-only']"),
		seeChat("ROOM_ONLY_RECENT_LINE"),
		chromedp.Poll(`(()=>{const h=document.querySelector('#today-chat-history');return !!h&&h.hidden&&h.childNodes.length===0&&!document.querySelector('#today-chat-history .tc-messages-link')})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	useChat(t, ctx,
		clickStill("#today-chat-agent"),
		clickStill("#today-chat-people .tc-agent[data-agent='key-ada']"),
		seeChat("RECENT_2H_DM_LINE"),
		chromedp.Poll(`!document.body.innerText.includes('OLD_25H_DM_LINE')&&!document.body.innerText.includes('ROOM_OLD_25H_LINE')&&document.querySelector('#today-chat-input')?.value==='Direct ping'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-send"),
		chromedp.Poll(`document.querySelector('#today-chat-input')?.value===''`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		seeChat("Direct ping"),
	)

	// Opening New message clears older view on compose, and with still only one To (Ada) and no Cc keeps direct chat and creates no room.
	useChat(t, ctx,
		clickStill("#today-chat-history .tc-messages-link"),
		seeChat("OLD_25H_DM_LINE"),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-recipients", chromedp.ByQuery),
		chromedp.Poll(`!document.body.innerText.includes('OLD_25H_DM_LINE')&&!document.body.innerText.includes('RECENT_2H_DM_LINE')&&!document.querySelector('#today-chat-readers')&&document.querySelector('#today-chat-title')?.textContent==='Conversation'&&document.querySelector('[data-rcpt="to"]')?.textContent.includes('Ada')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		typeChat("Still direct"),
		clickStill("#today-chat-send"),
		chromedp.Poll(`document.querySelector('#today-chat-input')?.value===''&&document.querySelector('#today-chat-title')?.textContent==='Ada'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		seeChat("Still direct"),
		seeChat("RECENT_2H_DM_LINE"),
	)

	// Narrow phone width keeps space between direct-chat title and state too.
	focusChatCardAtViewport(t, ctx, 390, 844)
	assertChatCardChromeAndBounds(t, ctx, "direct-390", false, true)

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.roomCreates) != 0 {
		t.Fatalf("expected 0 room creations for single-To direct chat, got %d: %+v", len(srv.roomCreates), srv.roomCreates)
	}
	if len(srv.dmPosts) != 2 {
		t.Fatalf("expected 2 direct chat posts, got %d: %+v", len(srv.dmPosts), srv.dmPosts)
	}
	// Nothing is deleted: the 25h-old line remains intact in the store.
	preserved := false
	for _, m := range srv.dmMessages {
		if m["text"] == "OLD_25H_DM_LINE" {
			preserved = true
		}
	}
	if !preserved {
		t.Fatalf("25h-old message was unexpectedly removed from message store")
	}

	// Paired phone preserves existing permissions: no local room composer or /meet/api/rooms fetches.
	phoneSrv := newMockChatmailServer()
	phoneSrv.phone = true
	_, pctx := startRoomDOM(t, phoneSrv)
	useChat(t, pctx,
		seeChat("Recent Ada hello"),
		chromedp.Poll(`(()=>{const b=document.querySelector('#today-chat-new-message');return !b||b.hidden})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	phoneSrv.mu.Lock()
	hits := phoneSrv.roomListHits
	phoneSrv.mu.Unlock()
	if hits != 0 {
		t.Fatalf("phone view must not fetch /meet/api/rooms, got %d hits", hits)
	}
}

// A-236: Any reader beyond one name in To (a second name in To or any name in Cc)
// opens one fresh local room whose roster is exactly the selected team members
// plus the sender, nobody else.
func TestRoomForAdditionalReaderHasExactRoster(t *testing.T) {
	srv := newMockChatmailServer()
	_, ctx := startRoomDOM(t, srv)

	// 1) Second name in To + one name in Cc -> exact roster [ada, biba, cai] + sender, no dora.
	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "biba"),
		selectOption("#today-chat-add-cc", "cai"),
		chromedp.Poll(`(()=>{
			if(document.querySelector('#today-chat-readers'))return false;
			const chipLabel=c=>{const n=c.cloneNode(true);n.querySelectorAll('button').forEach(b=>b.remove());return n.textContent.trim();};
			const toChips=[...document.querySelectorAll('[data-rcpt="to"] .tc-chip')];
			const ccChips=[...document.querySelectorAll('[data-rcpt="cc"] .tc-chip')];
			const allChips=[...document.querySelectorAll('#today-chat-card .tc-chip')];
			const addTo=document.querySelector('#today-chat-add-to');
			const addCc=document.querySelector('#today-chat-add-cc');
			const hasUnselected=(sel,val,label)=>!!sel&&sel.value===''&&[...sel.options].some(o=>!o.selected&&!o.disabled&&o.value===val&&o.textContent.trim()===label);
			return allChips.length===3&&
				toChips.length===2&&
				ccChips.length===1&&
				toChips.map(c=>c.dataset.member).join(',')==='ada,biba'&&
				toChips.map(chipLabel).join(',')==='Ada,Biba'&&
				ccChips.map(c=>c.dataset.member).join(',')==='cai'&&
				ccChips.every(c=>c.classList.contains('tc-chip-cc'))&&
				ccChips.map(chipLabel).join(',')==='Cai (no answer)'&&
				ccChips.every(c=>c.getAttribute('title')==='Gets the conversation when you add it under To')&&
				!allChips.some(c=>(c.dataset.member||'').toLowerCase()==='dora'||c.textContent.includes('Dora'))&&
				hasUnselected(addTo,'dora','Dora')&&
				hasUnselected(addCc,'dora','Dora');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		typeChat("Review the plan"),
		clickStill("#today-chat-send"),
		seeChat("Review the plan"),
		// After first send, To and Cc collapse into one line; tap expands and collapses actual chips.
		chromedp.Poll(`(()=>{
			const btn=document.querySelector('#today-chat-recipients-toggle');
			const sum=document.querySelector('#today-chat-recipients .tc-rcpt-summary')?.textContent||'';
			return !!btn&&btn.getAttribute('aria-expanded')==='false'&&sum==='Ada, Biba · Cc Cai'&&
				!document.querySelector('#today-chat-recipients [data-rcpt="to"]');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-recipients-toggle"),
		chromedp.Poll(`(()=>{
			const btn=document.querySelector('#today-chat-recipients-toggle');
			const toRow=document.querySelector('#today-chat-recipients [data-rcpt="to"]');
			const ccRow=document.querySelector('#today-chat-recipients [data-rcpt="cc"]');
			const ccChip=ccRow?.querySelector('.tc-chip-cc');
			return btn?.getAttribute('aria-expanded')==='true'&&!!toRow&&!!ccRow&&
				toRow.textContent.includes('Ada')&&toRow.textContent.includes('Biba')&&
				ccChip?.textContent.includes('Cai (no answer)')&&
				ccChip?.getAttribute('title')==='Gets the conversation when you add it under To';
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-recipients-toggle"),
		chromedp.Poll(`document.querySelector('#today-chat-recipients-toggle')?.getAttribute('aria-expanded')==='false'&&!document.querySelector('#today-chat-recipients [data-rcpt="to"]')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	// 2) Clicking New message from an active room starts a brand-new room, never reusing room-1.
	useChat(t, ctx,
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "ada"),
		selectOption("#today-chat-add-cc", "cai"),
		typeChat("FYI Cai, Ada please check"),
		clickStill("#today-chat-send"),
		seeChat("FYI Cai, Ada please check"),
		chromedp.Poll(`document.querySelector('#today-chat-recipients .tc-rcpt-summary')?.textContent==='Ada · Cc Cai'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.roomCreates) != 2 {
		t.Fatalf("expected 2 room creations, got %d: %+v", len(srv.roomCreates), srv.roomCreates)
	}
	first := srv.roomCreates[0]
	if strings.Join(first.ChatTo, ",") != "ada,biba" || strings.Join(first.ChatCc, ",") != "cai" {
		t.Fatalf("first room roster mismatch: to=%v cc=%v", first.ChatTo, first.ChatCc)
	}
	second := srv.roomCreates[1]
	if strings.Join(second.ChatTo, ",") != "ada" || strings.Join(second.ChatCc, ",") != "cai" {
		t.Fatalf("second room roster mismatch: to=%v cc=%v", second.ChatTo, second.ChatCc)
	}
	if len(srv.roomPosts) != 2 || srv.roomPosts[0].RoomID == srv.roomPosts[1].RoomID {
		t.Fatalf("new composition must create a fresh room, got posts %+v", srv.roomPosts)
	}
}

// A-236: An agent in Cc is not asked and its answers are not taken. The To line
// of a message in a room names only its addressees.
func TestRoomCcNeverAnswers(t *testing.T) {
	srv := newMockChatmailServer()
	srv.onPost = func(s *mockChatmailServer, room *mockRoomState, ev mockRoomEvent) {
		time.Sleep(40 * time.Millisecond)
		// Deliver a legitimate To reply and a stray Cc-only event to prove Cc answers are never taken.
		s.pushEvent(room.ID, mockRoomEvent{Speaker: "cai", Kind: "turn", Text: "STRAY_CC_ANSWER", TS: time.Now().UTC().Format(time.RFC3339)})
		s.pushEvent(room.ID, mockRoomEvent{Speaker: "ada", Kind: "turn", Text: "Ada official answer", TS: time.Now().UTC().Format(time.RFC3339)})
	}
	_, ctx := startRoomDOM(t, srv)

	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-cc", chromedp.ByQuery),
		selectOption("#today-chat-add-cc", "cai"),
		chromedp.Poll(`!document.querySelector('#today-chat-readers')&&document.querySelector('[data-rcpt="cc"] .tc-chip-cc')?.textContent.includes('(no answer)')&&document.querySelector('[data-rcpt="cc"] .tc-chip-cc')?.getAttribute('title')==='Gets the conversation when you add it under To'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		typeChat("Only Ada should answer"),
		clickStill("#today-chat-send"),
		seeChat("Ada official answer"),
		chromedp.Poll(`(()=>{const toLine=document.querySelector('.tc-to-line')?.textContent||'';return toLine==='To Ada'&&!document.querySelector('#today-chat-list').textContent.includes('STRAY_CC_ANSWER')})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.roomCreates) != 1 {
		t.Fatalf("expected 1 room created, got %d", len(srv.roomCreates))
	}
	if strings.Join(srv.roomCreates[0].ChatTo, ",") != "ada" || strings.Join(srv.roomCreates[0].ChatCc, ",") != "cai" {
		t.Fatalf("Cc member must not be in chat_to: %+v", srv.roomCreates[0])
	}
}

// A-237: Posting in a room addresses the To line, ignores @mentions in body for
// roster changes, and reuses the same room on follow-up messages.
func TestDOMRoomPostAddressesTo(t *testing.T) {
	srv := newMockChatmailServer()
	srv.onPost = func(s *mockChatmailServer, room *mockRoomState, ev mockRoomEvent) {
		time.Sleep(30 * time.Millisecond)
		s.pushEvent(room.ID, mockRoomEvent{Speaker: "ada", Kind: "turn", Text: "Ada saw: " + ev.Text, TS: time.Now().UTC().Format(time.RFC3339)})
		s.pushEvent(room.ID, mockRoomEvent{Speaker: "biba", Kind: "turn", Text: "Biba saw: " + ev.Text, TS: time.Now().UTC().Format(time.RFC3339)})
	}
	_, ctx := startRoomDOM(t, srv)

	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "biba"),
		selectOption("#today-chat-add-cc", "cai"),
		typeChat("Check @dora status"),
		clickStill("#today-chat-send"),
		seeChat("Ada saw: Check @dora status"),
		seeChat("Biba saw: Check @dora status"),
		chromedp.Poll(`document.querySelector('.tc-to-line')?.textContent==='To Ada, Biba'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		typeChat("Follow-up in same room"),
		clickStill("#today-chat-send"),
		seeChat("Ada saw: Follow-up in same room"),
		seeChat("Biba saw: Follow-up in same room"),
	)

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.roomCreates) != 1 {
		t.Fatalf("follow-up must reuse the same room (1 create), got %d", len(srv.roomCreates))
	}
	if len(srv.roomPosts) != 2 || srv.roomPosts[0].RoomID != srv.roomPosts[1].RoomID {
		t.Fatalf("expected 2 posts to the same room, got %+v", srv.roomPosts)
	}
	if srv.roomPosts[0].Text != "Check @dora status" || srv.roomPosts[1].Text != "Follow-up in same room" {
		t.Fatalf("unexpected post texts: %+v", srv.roomPosts)
	}
}

// A-238: A new room starts with an empty transcript; switching to a room clears
// private 1:1 display and isolates drafts, restoring them on return to 1:1.
func TestRoomNeverShowsDirectChatLines(t *testing.T) {
	srv := newMockChatmailServer()
	now := time.Now().UTC()
	srv.dmMessages = []map[string]any{
		{"role": "assistant", "seat": "assistant", "agent_key": "key-ada", "text": "PRIVATE_DM_SECRET_LINE", "ts": now.Add(-10 * time.Minute).Format(time.RFC3339)},
	}
	_, ctx := startRoomDOM(t, srv)

	// Start in 1:1 with secret message visible and a 1:1 draft typed.
	useChat(t, ctx,
		seeChat("PRIVATE_DM_SECRET_LINE"),
		typeChat("PRIVATE_DM_DRAFT_TEXT"),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "biba"),
		// Immediately on switch to room composition: private lines gone, private draft isolated.
		chromedp.Poll(`!document.body.innerText.includes('PRIVATE_DM_SECRET_LINE')&&document.querySelector('#today-chat-input').value===''`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		typeChat("Hello room"),
		clickStill("#today-chat-send"),
		seeChat("Hello room"),
		chromedp.Poll(`!document.body.innerText.includes('PRIVATE_DM_SECRET_LINE')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		// Return to Ada's 1:1 chat: private lines and private draft are restored.
		clickStill("#today-chat-agent"),
		clickStill("#today-chat-people .tc-agent[data-agent='key-ada']"),
		seeChat("PRIVATE_DM_SECRET_LINE"),
		chromedp.Poll(`document.querySelector('#today-chat-input').value==='PRIVATE_DM_DRAFT_TEXT'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
}

// A-239, A-250: Before the first send, the group page shows a plain visible
// notice that agents start fresh without private 1:1 chats and that agents here
// read and answer ("Agents here read and answer. To have work done, write to one
// agent."), with no page control to widen authority.
func TestDOMRoomFreshAgentsNotice(t *testing.T) {
	srv := newMockChatmailServer()
	_, ctx := startRoomDOM(t, srv)

	const (
		wantPrivateSentence  = "A running agent answers with what it already knows; an offline agent starts fresh. Your private 1:1 chats are not copied in."
		wantReadOnlySentence = "Agents here read and answer. To have work done, write to one agent."
		wantFullNotice       = wantPrivateSentence + " " + wantReadOnlySentence
	)
	assertFreshNoticeAndNoWidenControl := func(tag string) {
		t.Helper()
		var problem string
		useChat(t, ctx, chromedp.Evaluate(fmt.Sprintf(`(()=>{
			const bad=[];
			const card=document.querySelector('#today-chat-card');
			const n=document.querySelector('#today-chat-fresh-notice');
			const launch=document.querySelector('#today-chat-launch');
			if(!card||!n)return 'missing card or fresh notice';
			if(n.offsetWidth<=0||n.offsetHeight<=0)bad.push('fresh notice not visible');
			const text=(n.textContent||'').replace(/\s+/g,' ').trim();
			const low=text.toLowerCase();
			if(!text.includes(%q))bad.push('missing private 1:1 sentence: '+text);
			if(!text.includes(%q))bad.push('missing read-only sentence: '+text);
			if(text!==%q)bad.push('unexpected fresh notice text: '+text);
			if(low.includes('new local room'))bad.push('legacy new local room text present');
			if(n.querySelector('button,input,select,textarea,a'))bad.push('interactive control inside fresh notice');
			if(launch&&(!launch.hidden&&launch.offsetWidth>0))bad.push('launch bar visible in group view');
			for(const cb of card.querySelectorAll('input[type="checkbox"]')){
				if(!cb.hidden&&cb.offsetWidth>0)bad.push('visible checkbox control in group view');
			}
			const cardLow=(card.innerText||'').toLowerCase();
			for(const phrase of ['without asking','unattended','yolo','widen','allow unsafe','read-write','allow write','allow edit']){
				if(cardLow.includes(phrase))bad.push('widening text/control present: '+phrase);
			}
			for(const ctl of card.querySelectorAll('button,label,a,input,select')){
				if(ctl.hidden||ctl.offsetWidth<=0)continue;
				const label=((ctl.textContent||'')+' '+(ctl.getAttribute('aria-label')||'')+' '+(ctl.getAttribute('title')||'')).toLowerCase();
				if(/without asking|unattended|yolo|widen|unsafe|permission|read-write|allow write|allow edit/.test(label)){
					bad.push('widening control present: '+label.trim());
				}
			}
			return bad.join('; ');
		})()`, wantPrivateSentence, wantReadOnlySentence, wantFullNotice), &problem))
		if problem != "" {
			t.Fatalf("%s: %s", tag, problem)
		}
	}

	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "biba"),
		selectOption("#today-chat-add-cc", "cai"),
		chromedp.WaitVisible("#today-chat-fresh-notice", chromedp.ByQuery),
	)
	assertFreshNoticeAndNoWidenControl("compose-initial")

	for _, vp := range []struct {
		name string
		w, h int64
	}{
		{"fixture-compose-1280.png", 1280, 844},
		{"fixture-compose-390.png", 390, 844},
	} {
		focusChatCardAtViewport(t, ctx, vp.w, vp.h)
		assertChatCardChromeAndBounds(t, ctx, fmt.Sprintf("compose-%d", vp.w), true, false)
		assertFreshNoticeAndNoWidenControl(fmt.Sprintf("compose-%d", vp.w))
		var noticeProblem string
		useChat(t, ctx, chromedp.Evaluate(`(()=>{
			const list=document.querySelector('#today-chat-list'),form=document.querySelector('#today-chat-form'),n=document.querySelector('#today-chat-fresh-notice');
			if(!list||!form||!n)return 'missing notice';
			const lr=list.getBoundingClientRect(),fr=form.getBoundingClientRect(),nr=n.getBoundingClientRect();
			if(nr.height<=0||nr.top<lr.top-1||nr.bottom>lr.bottom+1||nr.bottom>fr.top+1||nr.left<lr.left-1||nr.right>lr.right+1)
				return 'fresh notice clipped: '+JSON.stringify([nr.top,nr.bottom,lr.top,lr.bottom,fr.top]);
			return '';
		})()`, &noticeProblem))
		if noticeProblem != "" {
			t.Fatalf("compose-%d: %s", vp.w, noticeProblem)
		}
		maybeCaptureChatmailShot(t, ctx, vp.name)
	}

	// An open empty group conversation (before its first message) also shows the
	// exact two-part fresh group notice with no control to widen authority.
	srv.mu.Lock()
	srv.rooms["room-empty"] = &mockRoomState{
		ID:           "room-empty",
		Topic:        "Ada and Biba",
		Human:        "person",
		Participants: []string{"ada", "biba"},
		ChatTo:       []string{"ada", "biba"},
		ChatCc:       []string{"cai"},
		Status:       "open",
	}
	srv.roomOrder = []string{"room-empty"}
	srv.mu.Unlock()
	focusChatCardAtViewport(t, ctx, 1280, 844)
	useChat(t, ctx,
		chromedp.Reload(),
		chromedp.WaitVisible("#today-chat-card", chromedp.ByQuery),
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-agent"),
		clickStill(".tc-room-row[data-room='room-empty']"),
		chromedp.WaitVisible("#today-chat-fresh-notice", chromedp.ByQuery),
	)
	assertFreshNoticeAndNoWidenControl("empty-room")
}

// A-240: A room survives reload with its own roster, transcript, and isolated
// writing draft, and reload never starts a new room or an agent turn.
func TestDOMRoomPersistsAfterReload(t *testing.T) {
	srv := newMockChatmailServer()
	srv.onPost = func(s *mockChatmailServer, room *mockRoomState, ev mockRoomEvent) {
		time.Sleep(30 * time.Millisecond)
		s.pushEvent(room.ID, mockRoomEvent{Speaker: "ada", Kind: "turn", Text: "Ada persisted reply", TS: time.Now().UTC().Format(time.RFC3339)})
	}
	_, ctx := startRoomDOM(t, srv)

	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "biba"),
		selectOption("#today-chat-add-cc", "cai"),
		typeChat("Persisted question"),
		clickStill("#today-chat-send"),
		seeChat("Ada persisted reply"),
		// Save an unsent room draft, verify isolation against Ada's 1:1 draft.
		typeChat("Unsent room draft"),
		clickStill("#today-chat-agent"),
		clickStill("#today-chat-people .tc-agent[data-agent='key-ada']"),
		chromedp.Poll(`document.querySelector('#today-chat-input').value===''`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		typeChat("Ada solo draft"),
		clickStill("#today-chat-agent"),
		clickStill(".tc-room-row"),
		chromedp.Poll(`document.querySelector('#today-chat-input').value==='Unsent room draft'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		// Reload the tab: same room, same collapsed roster summary, same transcript, same draft.
		chromedp.Reload(),
		seeChat("Persisted question"),
		seeChat("Ada persisted reply"),
		chromedp.Poll(`(()=>{const s=document.querySelector('#today-chat-recipients .tc-rcpt-summary')?.textContent||'';return s==='Ada, Biba · Cc Cai'&&document.querySelector('#today-chat-input')?.value==='Unsent room draft'})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.roomCreates) != 1 {
		t.Fatalf("reload must not create a new room, got %d creates", len(srv.roomCreates))
	}
	if len(srv.roomPosts) != 1 {
		t.Fatalf("reload must not start a new turn, got %d posts", len(srv.roomPosts))
	}
}

// A-243: If a To agent stops mid-turn, other To agents still answer and the
// page displays the room note naming who did not answer, fully visible above
// the writing box at both 1280 and 390 without date clipping.
func TestDOMRoomStoppedToStillGetsOtherReplies(t *testing.T) {
	srv := newMockChatmailServer()
	srv.onPost = func(s *mockChatmailServer, room *mockRoomState, ev mockRoomEvent) {
		time.Sleep(30 * time.Millisecond)
		s.pushEvent(room.ID, mockRoomEvent{Speaker: "ada", Kind: "turn", Text: "Ada finished the answer.", TS: time.Now().UTC().Format(time.RFC3339)})
		s.pushEvent(room.ID, mockRoomEvent{Speaker: "meet", Kind: "note", Text: "Biba did not answer (stopped).", TS: time.Now().UTC().Format(time.RFC3339)})
	}
	_, ctx := startRoomDOM(t, srv)

	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "biba"),
		selectOption("#today-chat-add-cc", "cai"),
		typeChat("Need both inputs"),
		clickStill("#today-chat-send"),
		seeChat("Ada finished the answer."),
		chromedp.Poll(`(()=>{const n=document.querySelector('.tc-room-note');return !!n&&n.textContent.includes('Biba')&&n.textContent.includes('did not answer')})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	checkRoomBounds := func(tag string, expectCollapsed bool) {
		t.Helper()
		var problem string
		useChat(t, ctx, chromedp.Evaluate(fmt.Sprintf(`(()=>{
			const bad=[];
			const list=document.querySelector('#today-chat-list');
			const form=document.querySelector('#today-chat-form');
			const day=list?.querySelector('.tc-day');
			const note=list?.querySelector('.tc-room-note');
			const msgs=[...(list?.querySelectorAll('.tc-msg')||[])];
			const toggle=document.querySelector('#today-chat-recipients-toggle');
			const sum=document.querySelector('#today-chat-recipients .tc-rcpt-summary');
			if(!list||!form||!day||!note||msgs.length<2||!toggle||!sum)
				return 'missing room transcript elements';
			if(sum.textContent!=='Ada, Biba · Cc Cai')
				bad.push('unexpected collapsed summary: '+sum.textContent);
			const tr=toggle.getBoundingClientRect();
			if(tr.height<=0||tr.height>40)
				bad.push('recipients summary not one line: height='+tr.height);
			if(%t && (toggle.getAttribute('aria-expanded')!=='false'||document.querySelector('#today-chat-recipients [data-rcpt]')))
				bad.push('expected collapsed recipients after send');
			const lr=list.getBoundingClientRect(),fr=form.getBoundingClientRect();
			const dr=day.getBoundingClientRect(),nr=note.getBoundingClientRect();
			if(%t && (dr.height<=0||dr.top<lr.top-0.5||dr.bottom>lr.bottom+0.5||dr.left<lr.left-0.5||dr.right>lr.right+0.5))
				bad.push('date line clipped: '+JSON.stringify([dr.top,dr.bottom,lr.top,lr.bottom]));
			if(nr.height<=0||nr.top<lr.top-0.5||nr.bottom>lr.bottom+0.5||nr.bottom>fr.top+0.5||nr.left<lr.left-0.5||nr.right>lr.right+0.5)
				bad.push('final note line clipped above writing box: '+JSON.stringify([nr.top,nr.bottom,lr.top,lr.bottom,fr.top]));
			if(%t){
				for(const [i,m] of msgs.entries()){
					const mr=m.getBoundingClientRect();
					if(mr.top<lr.top-0.5||mr.bottom>lr.bottom+0.5)
						bad.push('msg '+i+' clipped: '+JSON.stringify([mr.top,mr.bottom,lr.top,lr.bottom]));
				}
			}
			return bad.join('; ');
		})()`, expectCollapsed, expectCollapsed, expectCollapsed), &problem))
		if problem != "" {
			t.Fatalf("%s: %s", tag, problem)
		}
	}

	for _, vp := range []struct {
		name string
		w, h int64
	}{
		{"fixture-room-1280.png", 1280, 844},
		{"fixture-room-390.png", 390, 844},
	} {
		focusChatCardAtViewport(t, ctx, vp.w, vp.h)
		assertChatCardChromeAndBounds(t, ctx, fmt.Sprintf("room-%d", vp.w), true, false)
		checkRoomBounds(fmt.Sprintf("room-%d", vp.w), true)
		maybeCaptureChatmailShot(t, ctx, vp.name)
	}

	// At 390, tapping the one-line summary expands the chips while keeping the
	// final note fully visible above the writing box, and tapping again collapses.
	useChat(t, ctx,
		clickStill("#today-chat-recipients-toggle"),
		awaitRepaint(),
		chromedp.Poll(`document.querySelector('#today-chat-recipients-toggle')?.getAttribute('aria-expanded')==='true'&&!!document.querySelector('#today-chat-recipients [data-rcpt="to"]')&&!!document.querySelector('#today-chat-recipients [data-rcpt="cc"]')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	checkRoomBounds("room-390-expanded", false)
	useChat(t, ctx,
		clickStill("#today-chat-recipients-toggle"),
		awaitRepaint(),
		chromedp.Poll(`document.querySelector('#today-chat-recipients-toggle')?.getAttribute('aria-expanded')==='false'&&!document.querySelector('#today-chat-recipients [data-rcpt="to"]')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	checkRoomBounds("room-390-recollapsed", true)
}

// A-251: A direct chat with a live terminal keeps the Chat and Terminal
// switch at desktop and phone widths when the person has permission.
func TestDirectChatTerminalSwitch(t *testing.T) {
	srv := newMockChatmailServer()
	srv.canTerminal = true
	srv.seats = []map[string]any{
		{"id": "assistant", "agent_key": "key-ada", "name": "ada", "nick": "Ada", "live": true,
			"session_key": "ada-launch", "terminal": map[string]any{"watch": true}},
		{"id": "manager:11", "agent_key": "key-biba", "name": "biba", "nick": "Biba", "live": true,
			"session_key": "biba-launch", "terminal": map[string]any{"watch": true}},
	}
	if len(srv.members) < 3 {
		t.Fatalf("fixture must have at least 3 team members, got %d", len(srv.members))
	}
	_, ctx := startRoomDOM(t, srv)
	// Record which terminal was asked for instead of opening a real wire.
	useChat(t, ctx, chromedp.Evaluate(
		`window.__watched='';window.watchAgentTerminal=(viewer,key)=>{window.__watched=key;return{close(){},hide(){}}};true`, nil))
	pressed := func(chatOn, termOn bool) chromedp.Action {
		return chromedp.Poll(fmt.Sprintf(
			`document.querySelector('#today-chat-chat').getAttribute('aria-pressed')===%q&&document.querySelector('#today-chat-terminal').getAttribute('aria-pressed')===%q`,
			fmt.Sprint(chatOn), fmt.Sprint(termOn)), nil, chromedp.WithPollingTimeout(5*time.Second))
	}
	newMsgVisible := chromedp.Poll(`(()=>{
		const b=document.querySelector('#today-chat-new-message');
		const card=document.querySelector('#today-chat-card');
		if(!b||!card||b.hidden)return false;
		const r=b.getBoundingClientRect(),cr=card.getBoundingClientRect();
		const name=(b.getAttribute('aria-label')||b.textContent||'').trim();
		return name==='New message'&&r.width>0&&r.height>0&&r.left>=cr.left-1&&r.right<=cr.right+1&&r.right<=window.innerWidth+1;
	})()`, nil, chromedp.WithPollingTimeout(5*time.Second))
	viewerOn := `!document.querySelector('#today-chat-card .tc-viewer:not(.tc-idle)').hidden`
	viewerOff := `document.querySelector('#today-chat-card .tc-viewer:not(.tc-idle)').hidden`

	// Desktop width: Terminal opens the live screen, Chat returns, the switch
	// stays in place for another round, and the New message control stays visible.
	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		newMsgVisible,
		pressed(true, false),
		clickStill("#today-chat-terminal"),
		chromedp.Poll(`window.__watched==='ada-launch'&&`+viewerOn, nil, chromedp.WithPollingTimeout(5*time.Second)),
		pressed(false, true),
		newMsgVisible,
		clickStill("#today-chat-chat"),
		chromedp.Poll(viewerOff, nil, chromedp.WithPollingTimeout(5*time.Second)),
		pressed(true, false),
		chromedp.WaitVisible("#today-chat-input", chromedp.ByQuery),
		clickStill("#today-chat-terminal"),
		chromedp.Poll(`window.__watched==='ada-launch'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		pressed(false, true),
	)

	// Phone width: the same switch and visible New message control, including
	// after choosing another live agent from a roster with at least three names.
	useChat(t, ctx,
		chromedp.EmulateViewport(390, 844),
		clickStill("#today-chat-chat"),
		pressed(true, false),
		newMsgVisible,
		clickStill("#today-chat-terminal"),
		chromedp.Poll(`window.__watched==='ada-launch'&&`+viewerOn, nil, chromedp.WithPollingTimeout(5*time.Second)),
		pressed(false, true),
		newMsgVisible,
		clickStill("#today-chat-agent"),
		chromedp.Poll(`document.querySelectorAll('#today-chat-people .tc-agent').length>=3`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-people .tc-agent[data-agent='key-biba']"),
		chromedp.Poll(`document.querySelector('#today-chat-title')?.textContent==='Biba'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		pressed(true, false),
		newMsgVisible,
		clickStill("#today-chat-terminal"),
		chromedp.Poll(`window.__watched==='biba-launch'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		pressed(false, true),
		newMsgVisible,
	)
}

// A-252: In a group the person can select a participant name to open that
// agent's existing direct chat with Terminal selected. If no screen is
// available the existing explanation appears. The same access rules apply,
// including phone permission and no access through a relay. Only the person
// types in a terminal. Group turns remain read-only.
func TestGroupParticipantTerminal(t *testing.T) {
	srv := newMockChatmailServer()
	srv.canTerminal = true
	srv.seats = []map[string]any{
		{"id": "assistant", "agent_key": "key-ada", "name": "ada", "nick": "Ada", "live": true,
			"session_key": "ada-launch", "terminal": map[string]any{"watch": true}},
		{"id": "manager:11", "agent_key": "key-biba", "name": "biba", "nick": "Biba", "live": true,
			"session_key": "biba-launch", "terminal": map[string]any{"watch": true}},
		{"id": "member:dora", "agent_key": "key-dora", "name": "dora", "nick": "Dora", "live": true,
			"session_key": "dora-launch", "terminal": map[string]any{"watch": false, "reason": "No capture is available"}},
	}
	_, ctx := startRoomDOM(t, srv)
	useChat(t, ctx, chromedp.Evaluate(
		`window.__watched='';window.watchAgentTerminal=(viewer,key)=>{window.__watched=key;return{close(){},hide(){}}};true`, nil))

	// Open a group room: Ada and Biba in To, Cai and Dora in Cc.
	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		chromedp.Evaluate(`window.__linkColor=getComputedStyle(document.querySelector('#today-chat-history button.tc-messages-link')).color;true`, nil),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "biba"),
		selectOption("#today-chat-add-cc", "cai"),
		selectOption("#today-chat-add-cc", "dora"),
		typeChat("Group question"),
		clickStill("#today-chat-send"),
		seeChat("Group question"),
		// Collapsed: one compact line where EACH name is already a small
		// accessible button beside a separate accessible arrow toggle for
		// expansion, with no duplicate names.
		chromedp.Poll(`(()=>{
			const bar=document.querySelector('#today-chat-recipients .tc-rcpt-bar');
			const btn=document.querySelector('#today-chat-recipients-toggle');
			const sum=document.querySelector('#today-chat-recipients .tc-rcpt-summary');
			const br=bar?.getBoundingClientRect(),tr=btn?.getBoundingClientRect();
			const nameBtns=[...document.querySelectorAll('#today-chat-recipients button.tc-chip-name')];
			const sumBtns=[...(sum?.querySelectorAll('button.tc-chip-name')||[])];
			return !!bar&&!!btn&&!!sum&&
				btn.tagName==='BUTTON'&&btn.type==='button'&&
				btn.getAttribute('aria-expanded')==='false'&&
				!!(btn.getAttribute('aria-label')||'').trim()&&
				!btn.contains(sum)&&!sum.contains(btn)&&!btn.querySelector('.tc-chip-name')&&
				sum.textContent==='Ada, Biba · Cc Cai, Dora'&&
				!!br&&br.height>0&&br.height<=40&&
				!!tr&&tr.height>0&&tr.height<=40&&
				!document.querySelector('#today-chat-recipients [data-rcpt]')&&
				nameBtns.length===4&&sumBtns.length===4&&
				sumBtns.every(b=>b.tagName==='BUTTON'&&b.type==='button'&&b.getBoundingClientRect().width>0&&b.getBoundingClientRect().height>0&&parseFloat(getComputedStyle(b).paddingLeft)===0&&parseFloat(getComputedStyle(b).paddingRight)===0&&!!window.__linkColor&&getComputedStyle(b).color===window.__linkColor)&&
				sumBtns.map(b=>b.dataset.member).join(',')==='ada,biba,cai,dora'&&
				sumBtns.map(b=>b.textContent.trim()).join(',')==='Ada,Biba,Cai,Dora'&&
				sumBtns.every(b=>(b.getAttribute('aria-label')||'').includes(b.textContent.trim()));
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		// Collapsed click on Ada (already the active direct agent before the
		// room opened): must still exit the room and open Ada's direct chat
		// with Terminal selected.
		clickStill(`#today-chat-recipients .tc-rcpt-summary button.tc-chip-name[data-member="ada"]`),
		chromedp.Poll(`(()=>{
			const chat=document.querySelector('#today-chat-chat'),term=document.querySelector('#today-chat-terminal');
			const rcpt=document.querySelector('#today-chat-recipients');
			return window.__watched==='ada-launch'&&
				document.querySelector('#today-chat-title')?.textContent==='Ada'&&
				document.querySelector('#today-chat-input').placeholder==='Message Ada'&&
				term?.getAttribute('aria-pressed')==='true'&&chat?.getAttribute('aria-pressed')==='false'&&
				!document.querySelector('#today-chat-card .tc-viewer:not(.tc-idle)').hidden&&
				!!rcpt&&rcpt.hidden&&!rcpt.querySelector('.tc-chip-name')&&!rcpt.querySelector('[data-rcpt]');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	// Return to the room via picker (roster summary stays in picker), then
	// click Cc name Cai directly from the collapsed line: opens Cai's direct
	// chat with the existing no-screen explanation and watches nothing.
	useChat(t, ctx,
		clickStill("#today-chat-chat"),
		chromedp.Poll(`document.querySelector('#today-chat-card .tc-viewer:not(.tc-idle)').hidden`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-agent"),
		chromedp.Poll(`(()=>{
			const p=document.querySelector('#today-chat-people');
			const roomRow=p?.querySelector('.tc-room-row');
			const count=p?.querySelector('.tc-count');
			return !!roomRow&&roomRow.textContent.includes('Ada, Biba · Cc Cai, Dora')&&
				!!count&&count.textContent.includes('running session');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill(".tc-room-row"),
		chromedp.Poll(`document.querySelector('#today-chat-title')?.textContent==='Conversation'&&document.querySelector('#today-chat-recipients-toggle')?.getAttribute('aria-expanded')==='false'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill(`#today-chat-recipients .tc-rcpt-summary button.tc-chip-name[data-member="cai"]`),
		chromedp.Poll(`(()=>{
			const idle=document.querySelector('#today-chat-card .tc-idle[aria-label="No terminal"]');
			const viewer=document.querySelector('#today-chat-card .tc-viewer:not(.tc-idle)');
			const rcpt=document.querySelector('#today-chat-recipients');
			return window.__watched==='ada-launch'&&
				document.querySelector('#today-chat-title')?.textContent==='Cai'&&
				!!idle&&!idle.hidden&&
				idle.querySelector('p')?.textContent==='Unavailable. Cai has no running session, so there is no terminal to show.'&&
				viewer.hidden&&!!rcpt&&rcpt.hidden&&!rcpt.querySelector('.tc-chip-name');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	// Return to the room and tap the separate arrow to expand: each name is
	// still one accessible button, the toggle stays separate, and no name is
	// drawn twice. Then click To name Biba from the expanded row.
	useChat(t, ctx,
		clickStill("#today-chat-agent"),
		clickStill(".tc-room-row"),
		chromedp.Poll(`document.querySelector('#today-chat-title')?.textContent==='Conversation'&&document.querySelector('#today-chat-recipients-toggle')?.getAttribute('aria-expanded')==='false'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-recipients-toggle"),
		chromedp.Poll(`(()=>{
			const rcpt=document.querySelector('#today-chat-recipients');
			const btn=document.querySelector('#today-chat-recipients-toggle');
			const sum=document.querySelector('#today-chat-recipients .tc-rcpt-summary');
			const toRow=document.querySelector('#today-chat-recipients [data-rcpt="to"]');
			const ccRow=document.querySelector('#today-chat-recipients [data-rcpt="cc"]');
			if(!rcpt||!btn||!toRow||!ccRow||btn.getAttribute('aria-expanded')!=='true')return false;
			const allBtns=[...rcpt.querySelectorAll('button.tc-chip-name')];
			const toChips=[...toRow.querySelectorAll('.tc-chip')],ccChips=[...ccRow.querySelectorAll('.tc-chip')];
			const toBtns=toChips.map(c=>c.querySelector('button.tc-chip-name'));
			const ccBtns=ccChips.map(c=>c.querySelector('button.tc-chip-name'));
			const visibleText=rcpt.innerText||'';
			const once=n=>visibleText.split(n).length-1===1;
			return (!sum||sum.hidden)&&
				allBtns.length===4&&
				allBtns.every(b=>!!window.__linkColor&&getComputedStyle(b).color===window.__linkColor)&&
				toChips.length===2&&ccChips.length===2&&
				toBtns.every(b=>b&&b.tagName==='BUTTON'&&b.type==='button')&&
				ccBtns.every(b=>b&&b.tagName==='BUTTON'&&b.type==='button')&&
				toChips.every(c=>c.querySelectorAll('button').length===1)&&
				ccChips.every(c=>c.querySelectorAll('button').length===1)&&
				toBtns.map(b=>b.textContent.trim()).join(',')==='Ada,Biba'&&
				ccBtns.map(b=>b.textContent.trim()).join(',')==='Cai,Dora'&&
				toChips.every((c,i)=>c.textContent.trim()===toBtns[i].textContent.trim())&&
				ccChips.every((c,i)=>c.textContent.trim()===ccBtns[i].textContent.trim()+' (no answer)')&&
				ccChips.every(c=>c.getAttribute('title')==='Gets the conversation when you add it under To')&&
				toBtns.every((b,i)=>(b.getAttribute('aria-label')||'').includes(toBtns[i].textContent.trim()))&&
				ccBtns.every((b,i)=>(b.getAttribute('aria-label')||'').includes(ccBtns[i].textContent.trim()))&&
				['Ada','Biba','Cai','Dora'].every(once)&&
				!btn.querySelector('.tc-chip-name');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill(`#today-chat-recipients [data-rcpt="to"] .tc-chip[data-member="biba"] button.tc-chip-name`),
		chromedp.Poll(`(()=>{
			const chat=document.querySelector('#today-chat-chat'),term=document.querySelector('#today-chat-terminal');
			const rcpt=document.querySelector('#today-chat-recipients');
			return window.__watched==='biba-launch'&&
				document.querySelector('#today-chat-title')?.textContent==='Biba'&&
				document.querySelector('#today-chat-input').placeholder==='Message Biba'&&
				term?.getAttribute('aria-pressed')==='true'&&chat?.getAttribute('aria-pressed')==='false'&&
				!document.querySelector('#today-chat-card .tc-viewer:not(.tc-idle)').hidden&&
				!!rcpt&&rcpt.hidden&&!rcpt.querySelector('.tc-chip-name')&&!rcpt.querySelector('[data-rcpt]');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	// Dora's Cc name: same access rules. A seat without watch permission
	// opens its direct chat, keeps the Terminal tab itself disabled and
	// watches nothing.
	useChat(t, ctx,
		clickStill("#today-chat-chat"),
		chromedp.Poll(`document.querySelector('#today-chat-card .tc-viewer:not(.tc-idle)').hidden`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-agent"),
		clickStill(".tc-room-row"),
		chromedp.Poll(`document.querySelector('#today-chat-title')?.textContent==='Conversation'&&document.querySelector('#today-chat-recipients-toggle')?.getAttribute('aria-expanded')==='false'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-recipients-toggle"),
		clickStill(`#today-chat-recipients [data-rcpt="cc"] .tc-chip[data-member="dora"] button.tc-chip-name`),
		chromedp.Poll(`(()=>{
			const term=document.querySelector('#today-chat-terminal');
			const rcpt=document.querySelector('#today-chat-recipients');
			return window.__watched==='biba-launch'&&
				document.querySelector('#today-chat-title')?.textContent==='Dora'&&
				!!term&&!term.hidden&&term.disabled&&
				document.body.innerText.includes('No capture is available')&&
				document.querySelector('#today-chat-card .tc-idle[aria-label="No terminal"]').hidden&&
				!!rcpt&&rcpt.hidden;
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	// Group turns remain read-only: nothing was posted or typed anywhere and
	// the room transcript is unchanged.
	useChat(t, ctx,
		clickStill("#today-chat-agent"),
		clickStill(".tc-room-row"),
		seeChat("Group question"),
	)
	srv.mu.Lock()
	creates, posts, dmPosts := len(srv.roomCreates), len(srv.roomPosts), len(srv.dmPosts)
	srv.mu.Unlock()
	if creates != 1 || posts != 1 {
		t.Fatalf("participant buttons changed the room: %d create(s), %d post(s)", creates, posts)
	}
	if dmPosts != 0 {
		t.Fatalf("participant buttons typed into a direct chat: %d post(s)", dmPosts)
	}

	// Phone permission boundary: no local rooms on a phone, so no participant
	// buttons and no Terminal tab; the existing phone hint explains instead.
	phoneSrv := newMockChatmailServer()
	phoneSrv.phone = true
	phoneSrv.needTermPerm = true
	phoneSrv.seats = srv.seats
	_, pctx := startRoomDOM(t, phoneSrv)
	useChat(t, pctx,
		chromedp.Evaluate(
			`window.__watched='';window.watchAgentTerminal=(viewer,key)=>{window.__watched=key;return{close(){},hide(){}}};true`, nil),
		seeChat("Recent Ada hello"),
		chromedp.Poll(`(()=>{
			const newBtn=document.querySelector('#today-chat-new-message');
			const term=document.querySelector('#today-chat-terminal');
			return (!newBtn||newBtn.hidden)&&
				!document.querySelector('#today-chat-card .tc-chip-name')&&
				(!term||term.hidden)&&!window.__watched&&
				document.body.innerText.includes('Allow Terminal for this phone');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	phoneSrv.mu.Lock()
	hits := phoneSrv.roomListHits
	phoneSrv.mu.Unlock()
	if hits != 0 {
		t.Fatalf("phone view must not fetch /meet/api/rooms, got %d hits", hits)
	}

	// Relay boundary: on a hosted account view there are no rooms, no
	// participant names, no Terminal tab, and no /meet/ request.
	var relayHits atomic.Int32
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/", "/index.html":
			_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><div id="today-chat-slot" data-hosted="account"></div><script src="/chat.js"></script>`))
		case "/chat.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(artifact.TodayChat))
		case "/api/today/chat/messages":
			writeJSON(w, 200, map[string]any{
				"seats": []any{map[string]any{"id": "assistant", "agent_key": "key-ada", "name": "ada", "nick": "Ada",
					"live": true, "session_key": "ada-launch", "terminal": map[string]any{"watch": true}}},
				"messages": []any{map[string]any{"role": "assistant", "seat": "assistant", "agent_key": "key-ada",
					"text": "Relay hello", "ts": time.Now().UTC().Format(time.RFC3339)}},
			})
		default:
			if strings.HasPrefix(r.URL.Path, "/meet/") {
				relayHits.Add(1)
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(relaySrv.Close)
	relayTab, closeTab := chromedp.NewContext(ctx)
	defer closeTab()
	if err := chromedp.Run(relayTab,
		chromedp.Navigate(relaySrv.URL+"/"),
		chromedp.WaitVisible("#today-chat-card", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	useChat(t, relayTab,
		seeChat("Relay hello"),
		chromedp.Poll(`(()=>{
			const newBtn=document.querySelector('#today-chat-new-message');
			const term=document.querySelector('#today-chat-terminal');
			return (!newBtn||newBtn.hidden)&&
				!document.querySelector('#today-chat-card .tc-chip-name')&&
				!document.querySelector('#today-chat-recipients [data-rcpt]')&&
				(!term||term.hidden);
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	if relayHits.Load() != 0 {
		t.Fatalf("relay view reached /meet/: %d request(s)", relayHits.Load())
	}
}

// A-254: Original direct dropdown keeps its appearance and behavior with
// Conversations appended at the end only; beside it a plus inline-SVG button
// named New message (titled Write to several agents, >=44x44 on phone) opens a
// clean draft preselecting current To with no 1:1 lines or private unsent words
// even before adding a second name, leaks no history when removing a second
// name, restores all unsent words on Cancel via the existing control, and still
// uses the direct conversation when sending to a single To without Cc.
func TestNewMessageKeepsDirectDraft(t *testing.T) {
	srv := newMockChatmailServer()
	now := time.Now().UTC()
	srv.dmMessages = []map[string]any{
		{"role": "assistant", "seat": "assistant", "agent_key": "key-ada", "text": "OLD_25H_PRIVATE_LINE", "ts": now.Add(-25 * time.Hour).Format(time.RFC3339)},
		{"role": "assistant", "seat": "assistant", "agent_key": "key-ada", "text": "PRIVATE_1ON1_HISTORY_LINE", "ts": now.Add(-15 * time.Minute).Format(time.RFC3339)},
	}
	srv.rooms["room-existing"] = &mockRoomState{
		ID:           "room-existing",
		Topic:        "Ada and Biba",
		Human:        "person",
		Participants: []string{"ada", "biba"},
		ChatTo:       []string{"ada", "biba"},
		Status:       "open",
	}
	srv.roomOrder = []string{"room-existing"}
	_, ctx := startRoomDOM(t, srv)

	// 1) Check plus button attributes/SVG/size at 1280 and 390, and verify the
	// original direct dropdown order has Conversations appended at the end only.
	checkPlusButton := func(width int64) {
		t.Helper()
		focusChatCardAtViewport(t, ctx, width, 844)
		minSide := 38
		if width <= 640 {
			minSide = 44
		}
		var problem string
		useChat(t, ctx, chromedp.Evaluate(fmt.Sprintf(`(()=>{
			const bad=[];
			const agentBtn=document.querySelector('#today-chat-agent');
			const btn=document.querySelector('#today-chat-new-message');
			if(!agentBtn||!btn||btn.hidden)return 'missing agent or new-message button';
			if(btn.getAttribute('aria-label')!=='New message')bad.push('aria-label='+btn.getAttribute('aria-label'));
			if(btn.title!=='Write to several agents')bad.push('title='+btn.title);
			if(btn.textContent!=='')bad.push('unexpected textContent='+JSON.stringify(btn.textContent));
			const svgs=btn.querySelectorAll('svg');
			if(svgs.length!==1||svgs[0].namespaceURI!=='http://www.w3.org/2000/svg'||svgs[0].getAttribute('viewBox')!=='0 0 24 24'||svgs[0].getAttribute('aria-hidden')!=='true')
				bad.push('invalid inline plus svg');
			const ar=agentBtn.getBoundingClientRect(),br=btn.getBoundingClientRect();
			if(br.left<ar.right-1)bad.push('plus button not beside dropdown: '+JSON.stringify([ar.right,br.left]));
			if(br.width<%d-0.5||br.height<%d-0.5)bad.push('plus button size '+br.width+'x'+br.height+' < %dx%d');
			return bad.join('; ');
		})()`, minSide, minSide, minSide, minSide), &problem))
		if problem != "" {
			t.Fatalf("plus-%d: %s", width, problem)
		}
	}
	checkPlusButton(1280)
	checkPlusButton(390)
	focusChatCardAtViewport(t, ctx, 1280, 844)

	var dropdownProblem string
	useChat(t, ctx,
		seeChat("PRIVATE_1ON1_HISTORY_LINE"),
		clickStill("#today-chat-agent"),
		chromedp.WaitVisible("#today-chat-people", chromedp.ByQuery),
		chromedp.Evaluate(`(()=>{
			const pop=document.querySelector('#today-chat-people');
			if(!pop||pop.hidden)return 'dropdown not open';
			const kids=[...pop.children];
			const agentIdx=kids.map((el,i)=>el.classList.contains('tc-agent')?i:-1).filter(i=>i>=0);
			const linkIdx=kids.findIndex(el=>el.classList.contains('tc-team-link'));
			const countIdx=kids.findIndex(el=>el.classList.contains('tc-count'));
			const headIdx=kids.findIndex(el=>el.classList.contains('tc-room-heading'));
			const roomIdx=kids.map((el,i)=>el.classList.contains('tc-room-row')?i:-1).filter(i=>i>=0);
			if(agentIdx.length!==4)return 'expected 4 agent rows, got '+agentIdx.length;
			if(linkIdx!==1)return 'expected Change your assistant right after assistant row, got '+linkIdx;
			if(countIdx<=agentIdx.at(-1))return 'expected .tc-count after all agent rows: count='+countIdx+' lastAgent='+agentIdx.at(-1);
			if(headIdx!==countIdx+1)return 'Conversations heading must come at end after .tc-count: head='+headIdx+' count='+countIdx;
			if(kids[headIdx].textContent!=='Conversations')return 'unexpected heading: '+kids[headIdx].textContent;
			if(roomIdx.length!==1||roomIdx[0]!==kids.length-1)return 'room rows must be at very end: '+JSON.stringify(roomIdx)+' len='+kids.length;
			if(pop.innerText.includes('Invite'))return 'Invite button must not appear in direct dropdown';
			return '';
		})()`, &dropdownProblem),
	)
	if dropdownProblem != "" {
		t.Fatalf("direct dropdown structure: %s", dropdownProblem)
	}

	// Close dropdown, reveal 25h-old direct message too, and type private unsent words.
	useChat(t, ctx,
		clickStill("#today-chat-agent"),
		clickStill("#today-chat-history .tc-messages-link"),
		seeChat("OLD_25H_PRIVATE_LINE"),
		seeChat("PRIVATE_1ON1_HISTORY_LINE"),
		typeChat("Unsent private words for Ada"),
		chromedp.Poll(`document.querySelector('#today-chat-input')?.value==='Unsent private words for Ada'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	// 2) Press plus from direct: preselects Ada in To in a clean new draft with
	// NO 1:1 lines and NO private unsent words even before adding a second name.
	useChat(t, ctx,
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-recipients", chromedp.ByQuery),
		chromedp.Poll(`(()=>{
			const t=document.body.innerText;
			const toChips=[...document.querySelectorAll('[data-rcpt="to"] .tc-chip')];
			const ccChips=[...document.querySelectorAll('[data-rcpt="cc"] .tc-chip')];
			const hist=document.querySelector('#today-chat-history');
			const inp=document.querySelector('#today-chat-input');
			const btn=document.querySelector('#today-chat-new-message');
			const notice=document.querySelector('#today-chat-fresh-notice');
			return btn?.getAttribute('aria-expanded')==='true'&&
				toChips.length===1&&toChips[0].dataset.member==='ada'&&
				ccChips.length===0&&
				inp?.value===''&&
				(!hist||hist.hidden)&&
				!!notice&&!notice.hidden&&
				!t.includes('PRIVATE_1ON1_HISTORY_LINE')&&
				!t.includes('OLD_25H_PRIVATE_LINE')&&
				!t.includes('Unsent private words for Ada');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	maybeCaptureChatmailShot(t, ctx, "plus-clean-draft-1280.png")
	checkPlusButton(390)
	assertChatCardChromeAndBounds(t, ctx, "plus-compose-390", true, false)
	maybeCaptureChatmailShot(t, ctx, "plus-clean-draft-390.png")
	focusChatCardAtViewport(t, ctx, 1280, 844)

	// 3) Add a second name and remove it (and add/remove Cc): NO 1:1 history or
	// private unsent words leak when returning to a single To in compose.
	useChat(t, ctx,
		typeChat("Abandoned multi-agent draft"),
		selectOption("#today-chat-add-to", "biba"),
		chromedp.Poll(`document.querySelectorAll('[data-rcpt="to"] .tc-chip').length===2`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill(`[data-rcpt="to"] .tc-chip[data-member="biba"] button`),
		chromedp.Poll(`(()=>{
			const t=document.body.innerText;
			const toChips=[...document.querySelectorAll('[data-rcpt="to"] .tc-chip')];
			const hist=document.querySelector('#today-chat-history');
			const inp=document.querySelector('#today-chat-input');
			return toChips.length===1&&toChips[0].dataset.member==='ada'&&
				inp?.value==='Abandoned multi-agent draft'&&
				(!hist||hist.hidden)&&
				!t.includes('PRIVATE_1ON1_HISTORY_LINE')&&
				!t.includes('OLD_25H_PRIVATE_LINE')&&
				!t.includes('Unsent private words for Ada');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		selectOption("#today-chat-add-cc", "cai"),
		chromedp.Poll(`document.querySelectorAll('[data-rcpt="cc"] .tc-chip').length===1`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill(`[data-rcpt="cc"] .tc-chip[data-member="cai"] button`),
		chromedp.Poll(`(()=>{
			const t=document.body.innerText;
			return document.querySelectorAll('[data-rcpt="cc"] .tc-chip').length===0&&
				!t.includes('PRIVATE_1ON1_HISTORY_LINE')&&
				!t.includes('OLD_25H_PRIVATE_LINE')&&
				!t.includes('Unsent private words for Ada');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	// 4) Cancel via existing control (#today-chat-new-message toggle): returns to
	// Ada's direct chat with all unsent private words intact, and re-opening plus
	// starts clean again (no abandoned compose words, no private words).
	useChat(t, ctx,
		clickStill("#today-chat-new-message"),
		seeChat("PRIVATE_1ON1_HISTORY_LINE"),
		chromedp.Poll(`(()=>{
			const rec=document.querySelector('#today-chat-recipients');
			const btn=document.querySelector('#today-chat-new-message');
			const inp=document.querySelector('#today-chat-input');
			return (!rec||rec.hidden)&&
				btn?.getAttribute('aria-expanded')==='false'&&
				document.querySelector('#today-chat-title')?.textContent==='Ada'&&
				inp?.value==='Unsent private words for Ada'&&
				!document.body.innerText.includes('OLD_25H_PRIVATE_LINE');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-recipients", chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('#today-chat-input')?.value===''&&!document.body.innerText.includes('PRIVATE_1ON1_HISTORY_LINE')&&!document.body.innerText.includes('Abandoned multi-agent draft')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		// Cancel via choosing Ada in the direct dropdown also restores Ada's unsent words.
		clickStill("#today-chat-agent"),
		clickStill("#today-chat-people .tc-agent[data-agent='key-ada']"),
		seeChat("PRIVATE_1ON1_HISTORY_LINE"),
		chromedp.Poll(`document.querySelector('#today-chat-input')?.value==='Unsent private words for Ada'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	// 5) Sending to just one To without Cc still uses the direct conversation
	// (0 rooms created). First send Ada's direct draft, then send from single-To compose.
	useChat(t, ctx,
		clickStill("#today-chat-send"),
		seeChat("Unsent private words for Ada"),
		chromedp.Poll(`document.querySelector('#today-chat-input')?.value===''`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-recipients", chromedp.ByQuery),
		chromedp.Poll(`document.querySelectorAll('[data-rcpt="to"] .tc-chip').length===1&&!document.body.innerText.includes('PRIVATE_1ON1_HISTORY_LINE')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		typeChat("Single To from clean draft"),
		clickStill("#today-chat-send"),
		chromedp.Poll(`(()=>{
			const rec=document.querySelector('#today-chat-recipients');
			return (!rec||rec.hidden)&&
				document.querySelector('#today-chat-title')?.textContent==='Ada'&&
				document.querySelector('#today-chat-input')?.value==='';
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		seeChat("Single To from clean draft"),
		seeChat("PRIVATE_1ON1_HISTORY_LINE"),
	)

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.roomCreates) != 0 {
		t.Fatalf("expected 0 room creations for single-To send, got %d: %+v", len(srv.roomCreates), srv.roomCreates)
	}
	if len(srv.dmPosts) != 2 || srv.dmPosts[1]["text"] != "Single To from clean draft" {
		t.Fatalf("expected single-To compose send to post directly, got %+v", srv.dmPosts)
	}
}

// A-260, A-261: While a group reply is being prepared, the existing chat status
// (.tc-state) names only current To participants still writing (never Cc),
// reconciles on reply, failure, timeout, and reload without stale writing on
// old rooms, hides empty failed turns so only the room note speaks, adds no
// Stop button, and preserves 1:1 status behavior.
func TestDOMGroupWritingAndTimeout(t *testing.T) {
	srv := newMockChatmailServer()
	now := time.Now().UTC()
	srv.rooms["room-old"] = &mockRoomState{
		ID:           "room-old",
		Topic:        "Old conversation",
		Human:        "person",
		Participants: []string{"ada", "biba", "cai"},
		ChatTo:       []string{"ada", "biba"},
		ChatCc:       []string{"cai"},
		Status:       "open",
	}
	srv.roomOrder = []string{"room-old"}
	srv.roomEvents["room-old"] = []mockRoomEvent{
		{Speaker: "person", Kind: "human", To: "ada", AlsoTo: []string{"biba"}, Text: "Old question", TS: now.Add(-2 * time.Hour).Format(time.RFC3339)},
		{Speaker: "ada", Kind: "turn", Status: "ok", Text: "Old Ada reply", TS: now.Add(-2 * time.Hour).Format(time.RFC3339)},
	}
	_, ctx := startRoomDOM(t, srv)

	pollState := func(want string) chromedp.Action {
		return chromedp.Poll(fmt.Sprintf(
			`document.querySelector('#today-chat-agent .tc-state')?.textContent===%q`, want),
			nil, chromedp.WithPollingTimeout(5*time.Second))
	}

	// 1. Open a group room (To: Ada, Biba; Cc: Cai) and send a message.
	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "biba"),
		selectOption("#today-chat-add-cc", "cai"),
		typeChat("Check the build"),
		clickStill("#today-chat-send"),
		seeChat("Check the build"),
		pollState("Ada, Biba are writing…"),
		chromedp.Poll(`(()=>{
			const st=document.querySelector('#today-chat-agent .tc-state')?.textContent||'';
			return st.includes('Ada')&&st.includes('Biba')&&!st.includes('Cai')&&!document.querySelector('#today-chat-stop');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	// 2. Ada finishes replying -> Ada leaves status, Biba remains writing.
	srv.waitSub(t, "room-1")
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "ada", Kind: "turn", Status: "ok", Text: "Ada reply here", TS: time.Now().UTC().Format(time.RFC3339)})
	useChat(t, ctx,
		seeChat("Ada reply here"),
		pollState("Biba is writing…"),
	)

	// 3. Biba times out (empty timeout turn + room timeout note) -> Biba leaves
	// status, Ada's reply remains, and only ONE timeout note appears on page.
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "biba", Kind: "turn", Status: "timeout", Text: "", TS: time.Now().UTC().Format(time.RFC3339)})
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "meet", Kind: "note", Text: "Biba did not answer (took too long)", TS: time.Now().UTC().Format(time.RFC3339)})
	useChat(t, ctx,
		pollState("open"),
		chromedp.Poll(`(()=>{
			const notes=[...document.querySelectorAll('#today-chat-list .tc-room-note')].map(n=>n.textContent.trim());
			return notes.length===1&&notes[0]==='Biba did not answer (took too long)'&&
				document.querySelector('#today-chat-list').textContent.includes('Ada reply here');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	focusChatCardAtViewport(t, ctx, 1280, 844)
	assertChatCardChromeAndBounds(t, ctx, "timeout-1280", true, false)

	// 4. Reload finished room and open an old room -> no stale "writing".
	useChat(t, ctx,
		chromedp.Reload(),
		seeChat("Ada reply here"),
		pollState("open"),
		chromedp.Poll(`document.querySelectorAll('#today-chat-list .tc-room-note').length===1`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-agent"),
		clickStill(".tc-room-row[data-room='room-old']"),
		seeChat("Old Ada reply"),
		pollState("open"),
	)

	// 5. Reload while Biba is still writing -> still names Biba (never Cc),
	// reconciles on failure turn + note, and preserves 1:1 status behavior.
	useChat(t, ctx,
		clickStill("#today-chat-agent"),
		clickStill(".tc-room-row[data-room='room-1']"),
		seeChat("Ada reply here"),
		typeChat("Second check"),
		clickStill("#today-chat-send"),
		pollState("Ada, Biba are writing…"),
	)
	srv.waitSub(t, "room-1")
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "ada", Kind: "turn", Status: "ok", Text: "Ada second reply", TS: time.Now().UTC().Format(time.RFC3339)})
	useChat(t, ctx,
		seeChat("Ada second reply"),
		pollState("Biba is writing…"),
		chromedp.Reload(),
		seeChat("Ada second reply"),
		pollState("Biba is writing…"),
	)
	srv.waitSub(t, "room-1")
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "biba", Kind: "turn", Status: "error", Text: "", TS: time.Now().UTC().Format(time.RFC3339)})
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "meet", Kind: "note", Text: "Biba did not answer this message: its turn stopped.", TS: time.Now().UTC().Format(time.RFC3339)})
	useChat(t, ctx,
		pollState("open"),
		chromedp.Poll(`document.querySelectorAll('#today-chat-list .tc-room-note').length===2`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-agent"),
		clickStill("#today-chat-people .tc-agent[data-agent='key-ada']"),
		seeChat("Recent Ada hello"),
		chromedp.Poll(`document.querySelector('#today-chat-title')?.textContent==='Ada'&&document.querySelector('#today-chat-agent .tc-state')?.textContent==='ready'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
}

// A-281: Mixed failure and delivery states: one failed agent never hides another
// that is still waiting (queued or handed over unconfirmed), and a late answer
// still arrives and clears the waiting state.
func TestDOMGroupMixedFailureAndDeliveryStates(t *testing.T) {
	srv := newMockChatmailServer()
	_, ctx := startRoomDOM(t, srv)

	pollState := func(want string) chromedp.Action {
		return chromedp.Poll(fmt.Sprintf(
			`document.querySelector('#today-chat-agent .tc-state')?.textContent===%q`, want),
			nil, chromedp.WithPollingTimeout(5*time.Second))
	}

	// 1. Open group To: Ada, Biba; Cc: Cai. Post question -> Ada queued, Biba failed + note.
	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-add-to", chromedp.ByQuery),
		selectOption("#today-chat-add-to", "biba"),
		selectOption("#today-chat-add-cc", "cai"),
		typeChat("Check mixed failure"),
		clickStill("#today-chat-send"),
		seeChat("Check mixed failure"),
	)
	srv.waitSub(t, "room-1")
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "ada", Kind: "delivery", Status: "queued", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "biba", Kind: "delivery", Status: "failed", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "meet", Kind: "note", Text: "Biba did not answer this message: its turn stopped.", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	useChat(t, ctx,
		pollState("Ada queued"),
		chromedp.Poll(`(()=>{
			const notes=[...document.querySelectorAll('#today-chat-list .tc-room-note')].map(n=>n.textContent.trim());
			return notes.length===1&&notes[0]==='Biba did not answer this message: its turn stopped.'&&
				document.querySelectorAll('#today-chat-list .tc-msg').length===1;
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)

	// 2. Late live answer from Ada arrives -> visible and clears state to open.
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "ada", Kind: "message", Status: "answered", Text: "Ada late live reply", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	useChat(t, ctx,
		seeChat("Ada late live reply"),
		pollState("open"),
	)

	// 3. Second round: Ada handed over but unconfirmed, Biba failed -> state shows unconfirmed, then late answer clears.
	useChat(t, ctx,
		typeChat("Check unconfirmed"),
		clickStill("#today-chat-send"),
		seeChat("Check unconfirmed"),
	)
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "ada", Kind: "delivery", Status: "unconfirmed", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "biba", Kind: "delivery", Status: "failed", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "meet", Kind: "note", Text: "Biba did not answer this message: its turn stopped.", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	useChat(t, ctx,
		pollState("Ada handed over (unconfirmed)"),
	)
	srv.pushEvent("room-1", mockRoomEvent{Speaker: "ada", Kind: "message", Status: "answered", Text: "Ada unconfirmed late reply", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	useChat(t, ctx,
		seeChat("Ada unconfirmed late reply"),
		pollState("open"),
	)

	// 4. Overlapping questions: Q3 (m-3) and Q4 (m-4). An older failure note
	// tied to Q3 (reply_to: m-3) arriving after Q4 must NOT hide Biba waiting on Q4.
	useChat(t, ctx,
		typeChat("Question 3 overlapping"),
		clickStill("#today-chat-send"),
		seeChat("Question 3 overlapping"),
		typeChat("Question 4 overlapping"),
		clickStill("#today-chat-send"),
		seeChat("Question 4 overlapping"),
	)
	srv.pushEvent("room-1", mockRoomEvent{ReplyTo: "m-4", Speaker: "ada", Kind: "delivery", Status: "delivered", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	srv.pushEvent("room-1", mockRoomEvent{ReplyTo: "m-4", Speaker: "biba", Kind: "delivery", Status: "queued", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	srv.pushEvent("room-1", mockRoomEvent{ReplyTo: "m-3", Speaker: "meet", Kind: "note", Text: "Biba did not answer this message: its turn stopped.", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	useChat(t, ctx,
		pollState("Ada is writing…; Biba queued"),
	)
	srv.pushEvent("room-1", mockRoomEvent{ReplyTo: "m-4", Speaker: "ada", Kind: "message", Status: "answered", Text: "Ada Q4 reply", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	useChat(t, ctx,
		seeChat("Ada Q4 reply"),
		pollState("Biba queued"),
	)
	srv.pushEvent("room-1", mockRoomEvent{ReplyTo: "m-4", Speaker: "meet", Kind: "note", Text: "Biba did not answer this message: its turn stopped.", TS: time.Now().UTC().Format(time.RFC3339Nano)})
	useChat(t, ctx,
		pollState("open"),
	)
}
