// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/webconsole/artifact"
)

// TEMP-LIMIT A-257: members using opencode remain in the original agents list
// and 1:1 direct chat, while being excluded from new group To/Cc (including
// starting a draft from an opencode agent's direct chat). Filtering uses
// member.tool, never name substrings.
func TestTodayChatOpencodeExcludedFromGroupDOM(t *testing.T) {
	now := time.Now().UTC()
	srv := newMockChatmailServer()
	srv.members = []map[string]any{
		{"agent_key": "key-ada", "name": "ada", "nick": "Ada", "tool": "claude"},
		{"agent_key": "key-biba", "name": "biba", "nick": "Biba", "tool": "codex"},
		{"agent_key": "key-fox", "name": "quiet-fox", "nick": "Fox", "tool": "opencode"},
		{"agent_key": "key-lookalike", "name": "opencode-lookalike", "nick": "OpenCode Lookalike", "tool": "claude"},
	}
	srv.seats = []map[string]any{
		{"id": "assistant", "agent_key": "key-ada", "name": "ada", "nick": "Ada", "live": true},
		{"id": "manager:11", "agent_key": "key-biba", "name": "biba", "nick": "Biba", "live": true, "task": "Release"},
		{"id": "member:quiet-fox", "agent_key": "key-fox", "name": "quiet-fox", "nick": "Fox", "live": true},
	}
	srv.dmMessages = []map[string]any{
		{"role": "assistant", "seat": "assistant", "agent_key": "key-ada", "text": "Recent Ada hello", "ts": now.Add(-2 * time.Hour).Format(time.RFC3339)},
		{"role": "assistant", "seat": "member:quiet-fox", "agent_key": "key-fox", "text": "Direct Fox hello", "ts": now.Add(-1 * time.Hour).Format(time.RFC3339)},
	}

	_, ctx := startRoomDOM(t, srv)

	// 1) Original agents list and 1:1 direct chat still present for opencode member.
	useChat(t, ctx,
		seeChat("Recent Ada hello"),
		clickStill("#today-chat-agent"),
		chromedp.Poll(`(()=>{
			const rows=[...document.querySelectorAll('#today-chat-people .tc-agent')].map(r=>r.dataset.agent);
			return rows.includes('key-ada')&&rows.includes('key-biba')&&rows.includes('key-fox')&&rows.includes('key-lookalike');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickStill("#today-chat-people .tc-agent[data-agent='key-fox']"),
		seeChat("Direct Fox hello"),
		chromedp.Poll(`document.querySelector('#today-chat-title')?.textContent==='Fox'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		typeChat("Direct ping to Fox"),
		clickStill("#today-chat-send"),
		chromedp.Poll(`document.querySelector('#today-chat-input')?.value===''&&!document.querySelector('#today-chat-agent')?.disabled`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
	srv.mu.Lock()
	if len(srv.dmPosts) != 1 || srv.dmPosts[0]["text"] != "Direct ping to Fox" || srv.dmPosts[0]["seat"] != "member:quiet-fox" {
		srv.mu.Unlock()
		t.Fatalf("unexpected 1:1 direct chat post for opencode member: %+v", srv.dmPosts)
	}
	srv.mu.Unlock()

	// 2) Starting a new group draft from Fox's direct chat leaves To empty and
	// excludes quiet-fox from To and Cc while keeping opencode-lookalike eligible.
	useChat(t, ctx,
		clickStill("#today-chat-new-message"),
		chromedp.WaitVisible("#today-chat-recipients", chromedp.ByQuery),
		chromedp.Poll(`(()=>{
			const toChips=[...document.querySelectorAll('[data-rcpt="to"] .tc-chip')];
			const ccChips=[...document.querySelectorAll('[data-rcpt="cc"] .tc-chip')];
			const addTo=[...document.querySelectorAll('#today-chat-add-to option')].map(o=>o.value).filter(Boolean);
			const addCc=[...document.querySelectorAll('#today-chat-add-cc option')].map(o=>o.value).filter(Boolean);
			const send=document.querySelector('#today-chat-send');
			return toChips.length===0&&ccChips.length===0&&
				!!send&&send.disabled&&
				!addTo.includes('quiet-fox')&&!addCc.includes('quiet-fox')&&
				addTo.includes('ada')&&addTo.includes('biba')&&addTo.includes('opencode-lookalike')&&
				addCc.includes('ada')&&addCc.includes('biba')&&addCc.includes('opencode-lookalike');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		selectOption("#today-chat-add-to", "ada"),
		selectOption("#today-chat-add-cc", "opencode-lookalike"),
		chromedp.Poll(`(()=>{
			const toChips=[...document.querySelectorAll('[data-rcpt="to"] .tc-chip')].map(c=>c.dataset.member);
			const ccChips=[...document.querySelectorAll('[data-rcpt="cc"] .tc-chip')].map(c=>c.dataset.member);
			const addTo=[...document.querySelectorAll('#today-chat-add-to option')].map(o=>o.value).filter(Boolean);
			const addCc=[...document.querySelectorAll('#today-chat-add-cc option')].map(o=>o.value).filter(Boolean);
			return toChips.join(',')==='ada'&&ccChips.join(',')==='opencode-lookalike'&&
				!addTo.includes('quiet-fox')&&!addCc.includes('quiet-fox');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		typeChat("Group without Fox"),
		clickStill("#today-chat-send"),
		seeChat("Group without Fox"),
	)
	srv.mu.Lock()
	if len(srv.roomCreates) != 1 ||
		strings.Join(srv.roomCreates[0].ChatTo, ",") != "ada" ||
		strings.Join(srv.roomCreates[0].ChatCc, ",") != "opencode-lookalike" {
		srv.mu.Unlock()
		t.Fatalf("unexpected created group roster: %+v", srv.roomCreates)
	}
	srv.mu.Unlock()

	// 3) When only 1 eligible non-opencode member and 1 opencode member exist,
	// New message is hidden while the original agents list still has both.
	oneEligible := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/today/", "/today/index.html":
			_, _ = w.Write([]byte(`<!doctype html><meta charset="utf-8"><div id="today-chat-slot"></div><script src="/chat.js"></script>`))
		case "/chat.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(artifact.TodayChat))
		case "/api/team":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"members": []map[string]any{
					{"agent_key": "key-ada", "name": "ada", "nick": "Ada", "tool": "claude"},
					{"agent_key": "key-fox", "name": "quiet-fox", "nick": "Fox", "tool": "opencode"},
				},
			})
		case "/api/today/chat/messages":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"can_start":      true,
				"assistant_name": "Ada",
				"seats": []map[string]any{
					{"id": "assistant", "agent_key": "key-ada", "name": "ada", "nick": "Ada", "live": true},
					{"id": "member:quiet-fox", "agent_key": "key-fox", "name": "quiet-fox", "nick": "Fox", "live": true},
				},
				"messages": []map[string]any{
					{"role": "assistant", "seat": "assistant", "agent_key": "key-ada", "text": "Only Ada eligible", "ts": now.Add(-time.Hour).Format(time.RFC3339)},
				},
			})
		case "/meet/api/rooms":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(oneEligible.Close)

	tab2, closeTab := chromedp.NewContext(ctx)
	defer closeTab()
	if err := chromedp.Run(tab2,
		chromedp.Navigate(oneEligible.URL+"/today/"),
		chromedp.WaitVisible("#today-chat-card", chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	useChat(t, tab2,
		seeChat("Only Ada eligible"),
		chromedp.Poll(`(()=>{
			const b=document.querySelector('#today-chat-new-message');
			const rows=[...document.querySelectorAll('#today-chat-people .tc-agent')].map(r=>r.dataset.agent);
			return (!b||b.hidden)&&rows.includes('key-ada')&&rows.includes('key-fox');
		})()`, nil, chromedp.WithPollingTimeout(5*time.Second)),
	)
}
