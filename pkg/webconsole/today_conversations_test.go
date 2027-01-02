// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/coopauth"
)

// writeConversationRoom writes one room of the meet store as files, the way
// the store keeps it, so the console reads it through the real meet code.
func writeConversationRoom(t *testing.T, dir string, state map[string]any, events ...map[string]any) {
	t.Helper()
	room := filepath.Join(dir, state["id"].(string))
	if err := os.MkdirAll(room, 0o700); err != nil {
		t.Fatal(err)
	}
	state["schema"] = "bashy-meet-v1"
	b, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(room, "state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range events {
		b, _ := json.Marshal(e)
		lines = append(lines, string(b))
	}
	if err := os.WriteFile(filepath.Join(room, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func conversationStore(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BASHY_MEET_DIR", dir)
	owner := currentOSUser()
	ts := time.Now().UTC().Add(-time.Hour)
	at := func(m int) string { return ts.Add(time.Duration(m) * time.Minute).Format(time.RFC3339) }
	group := func(id, human, q string, m int) {
		writeConversationRoom(t, dir, map[string]any{"id": id, "topic": "Ada and Biba", "participants": []string{"ada", "biba"},
			"chat_to": []string{"ada", "biba"}, "human": human, "initiator": human, "status": "open", "created": at(m)},
			map[string]any{"speaker": human, "kind": "human", "to": "ada", "text": q, "ts": at(m + 1)})
	}
	group("g-one", owner, "First group question", 1)
	group("g-two", owner, "Second group question", 2)
	group("g-mallory", "mallory", "MALLORY_GROUP", 3)
	writeConversationRoom(t, dir, map[string]any{"id": "dm-owner", "name": "dm-" + owner + "-assistant", "permanent": true,
		"dm_role": "assistant", "human": owner, "initiator": owner, "status": "open", "created": at(0)},
		map[string]any{"speaker": owner, "kind": "human", "text": "PRIVATE_DIRECT_QUESTION", "ts": at(4), "today": map[string]any{"id": "1", "seat": "assistant", "agent_key": "key-ada"}},
		map[string]any{"speaker": "Ada", "kind": "turn", "text": "PRIVATE_DIRECT_ANSWER", "ts": at(5), "today": map[string]any{"id": "1", "seat": "assistant", "agent_key": "key-ada"}})
}

// A-264: only the owner lists or opens conversations, and only their own.
// An agent, a visitor, a paired device without the right (A-267 covers
// the phone with it, TestConversationPhoneRights) and
// another person's session get nothing; an ID alone grants nothing; a
// direct chat never reaches the board or the group list.
func TestConversationAccess(t *testing.T) {
	isolateNeedsStore(t)
	h, s, ownerCookie := newTodayChatTestServer(t)
	conversationStore(t)
	const host, origin = "127.0.0.1:8080", "http://127.0.0.1:8080"
	do := func(path string, cookie *http.Cookie, mutate func(*http.Request)) *httptest.ResponseRecorder {
		method, body := http.MethodGet, ""
		if path == "rename" {
			method, path, body = http.MethodPost, "/api/today/conversations/title", `{"id":"group:g-one","title":"Taken over"}`
		}
		r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		r.RemoteAddr, r.Host = "127.0.0.1:5555", host
		r.Header.Set("Origin", origin)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if mutate != nil {
			mutate(r)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := do("/api/today/conversations", ownerCookie, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("owner list = %d %s", w.Code, w.Body.String())
	}
	var got struct {
		Conversations []struct{ ID, Kind, Title string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range got.Conversations {
		ids = append(ids, c.ID)
	}
	if strings.Join(ids, ",") != "direct:key-ada,group:g-two,group:g-one" {
		t.Fatalf("owner list = %v", ids)
	}
	if strings.Contains(w.Body.String(), "MALLORY") || strings.Contains(w.Body.String(), "PRIVATE_DIRECT_ANSWER") {
		t.Fatalf("list leaks: %s", w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("list may be cached")
	}
	open := "/api/today/conversations/open?id=" + url.QueryEscape("direct:key-ada")
	if w := do(open, ownerCookie, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "PRIVATE_DIRECT_ANSWER") {
		t.Fatalf("owner open = %d %s", w.Code, w.Body.String())
	}
	if w := do("/api/today/conversations/open?id="+url.QueryEscape("group:g-mallory"), ownerCookie, nil); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "MALLORY") {
		t.Fatalf("an ID alone opened another person's group: %d %s", w.Code, w.Body.String())
	}

	if s.pairing == nil {
		s.pairing = newPairStore(filepath.Join(t.TempDir(), "pair.json"))
	}
	mintDevice := func(id string, scopes []string) *http.Cookie {
		t.Helper()
		if err := s.pairing.mutate(func(st *pairState) error {
			now := time.Now()
			if st.Grant == nil {
				st.Grant = &grant{ID: "g1", Issued: now, Expires: now.Add(time.Hour)}
			}
			st.Devices = append(st.Devices, device{ID: id, Grant: st.Grant.ID, Scope: scopes, Issued: now, Expires: now.Add(time.Hour)})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		tok, err := s.sessions.Mint(deviceSubject(currentOSUser(), id))
		if err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: sessionCookie, Value: tok}
	}
	other, err := s.sessions.Mint("mallory")
	if err != nil {
		t.Fatal(err)
	}
	refused := map[string]struct {
		cookie *http.Cookie
		mutate func(*http.Request)
	}{
		"agent on loopback":      {nil, nil},
		"visitor via the cloud":  {ownerCookie, func(r *http.Request) { r.Header.Set(coopauth.HdrForwardedPrefix, "/matrix/h/host/app/console") }},
		"device without a right": {mintDevice("dev-default", defaultDeviceScope), nil},
		"another person":         {&http.Cookie{Name: sessionCookie, Value: other}, nil},
		"foreign origin":         {ownerCookie, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }},
	}
	for name, c := range refused {
		for _, path := range []string{"/api/today/conversations", open, "rename"} {
			w := do(path, c.cookie, c.mutate)
			if w.Code == http.StatusOK || strings.Contains(w.Body.String(), "key-ada") || strings.Contains(w.Body.String(), "PRIVATE") ||
				strings.Contains(w.Body.String(), "group question") {
				t.Fatalf("%s got %s: %d %s", name, path, w.Code, w.Body.String())
			}
		}
	}

	// Nobody but the owner renamed anything; the owner can, only their own.
	if w := do("/api/today/conversations", ownerCookie, nil); strings.Contains(w.Body.String(), "Taken over") {
		t.Fatalf("a refused caller renamed: %s", w.Body.String())
	}
	post := func(body string) *httptest.ResponseRecorder {
		return do("", ownerCookie, func(r *http.Request) {
			r.Method, r.URL.Path, r.Body = http.MethodPost, "/api/today/conversations/title", io.NopCloser(strings.NewReader(body))
		})
	}
	if w := post(`{"id":"group:g-mallory","title":"mine"}`); w.Code != http.StatusNotFound {
		t.Fatalf("owner renamed another person's group: %d %s", w.Code, w.Body.String())
	}
	if w := post(`{"id":"group:g-one","title":"<i>First</i>"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"renamed":true`) {
		t.Fatalf("owner rename = %d %s", w.Code, w.Body.String())
	}
	if w := do("/api/today/conversations", ownerCookie, nil); !strings.Contains(w.Body.String(), `"title":"\u003ci\u003eFirst\u003c/i\u003e"`) ||
		!strings.Contains(w.Body.String(), `"direct:key-ada"`) {
		t.Fatalf("renamed title not kept: %s", w.Body.String())
	}

	// Direct chats never appear to a group or on the board.
	if posts, err := bus.Posts(); err != nil || strings.Contains(func() string { b, _ := json.Marshal(posts); return string(b) }(), "PRIVATE") {
		t.Fatalf("board carries a direct chat: %v", err)
	}
}

// A-267: the owner's directly paired phone lists and opens conversations
// with the chat read right and renames only with the write right too, through
// the same chatAccess decision the chat rooms use (their cases are in
// TestChatRoomAccess*). Pairing alone grants nothing; a device paired for
// another person, a relayed request, a foreign Origin, a visitor, an agent
// on loopback and another person get nothing.
func TestConversationPhoneRights(t *testing.T) {
	isolateNeedsStore(t)
	h, s, ownerCookie := newTodayChatTestServer(t)
	conversationStore(t)
	const host, origin = "127.0.0.1:8080", "http://127.0.0.1:8080"
	if s.pairing == nil {
		s.pairing = newPairStore(filepath.Join(t.TempDir(), "pair.json"))
	}
	mint := func(id, principal string, scopes []string) *http.Cookie {
		t.Helper()
		if err := s.pairing.mutate(func(st *pairState) error {
			now := time.Now()
			if st.Grant == nil {
				st.Grant = &grant{ID: "g1", Issued: now, Expires: now.Add(time.Hour)}
			}
			st.Devices = append(st.Devices, device{ID: id, Grant: st.Grant.ID, Scope: scopes, Principal: principal, Issued: now, Expires: now.Add(time.Hour)})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		tok, err := s.sessions.Mint(deviceSubject(currentOSUser(), id))
		if err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: sessionCookie, Value: tok}
	}
	base := append([]string{"today"}, defaultDeviceScope...)
	read := append(append([]string{}, base...), scopeTodayChatRead)
	both := append(append([]string{}, read...), scopeTodayChatWrite)

	type action struct {
		name, method, path, body string
		write                    bool
		secret                   string
	}
	open := "/api/today/conversations/open?id=" + url.QueryEscape("direct:key-ada")
	list := action{"list", "GET", "/api/today/conversations", "", false, "group:g-one"}
	actions := []action{
		list,
		{"open", "GET", open, "", false, "PRIVATE_DIRECT_ANSWER"},
		{"rename", "POST", "/api/today/conversations/title", `{"id":"group:g-one","title":"Phone title"}`, true, "Phone title"},
	}
	do := func(a action, cookie *http.Cookie, mutate func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(a.method, "http://"+host+a.path, strings.NewReader(a.body))
		if a.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		r.RemoteAddr, r.Host = "127.0.0.1:5555", host
		r.Header.Set("Origin", origin)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if mutate != nil {
			mutate(r)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	refused := map[string]struct {
		cookie *http.Cookie
		mutate func(*http.Request)
		writes bool // refused only on write actions
	}{
		"paired, no right":      {mint("dev-none", "", base), nil, false},
		"read right only":       {mint("dev-ro", "", read), nil, true},
		"device of another":     {mint("dev-mallory", "mallory", both), nil, false},
		"relayed phone":         {mint("dev-relay", "", both), func(r *http.Request) { r.Header.Set("X-Forwarded-For", "203.0.113.9") }, false},
		"phone, foreign origin": {mint("dev-origin", "", both), func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, false},
		"visitor via the hub":   {ownerCookie, func(r *http.Request) { r.Header.Set(coopauth.HdrForwardedPrefix, "/matrix/h/host/app/console") }, false},
		"agent on loopback":     {nil, nil, false},
		"another person": {func() *http.Cookie {
			tok, _ := s.sessions.Mint("mallory")
			return &http.Cookie{Name: sessionCookie, Value: tok}
		}(), nil, false},
		"owner, foreign origin": {ownerCookie, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, false},
	}
	for name, c := range refused {
		for _, a := range actions {
			if c.writes && !a.write {
				continue
			}
			w := do(a, c.cookie, c.mutate)
			body := w.Body.String()
			if w.Code < 400 || strings.Contains(body, "group question") || strings.Contains(body, "PRIVATE") ||
				strings.Contains(body, "g-one") || strings.Contains(body, "key-ada") {
				t.Fatalf("%s: %s = %d %s", name, a.name, w.Code, body)
			}
		}
	}
	if w := do(list, ownerCookie, nil); strings.Contains(w.Body.String(), "Phone title") {
		t.Fatalf("a refused caller renamed: %s", w.Body.String())
	}

	// Allowed: the read right lists and opens, both rights rename.
	for _, a := range actions[:2] {
		if w := do(a, mint("dev-read-"+a.name, "", read), nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), a.secret) {
			t.Fatalf("read right: %s = %d %s", a.name, w.Code, w.Body.String())
		}
	}
	if w := do(actions[2], mint("dev-rw", "", both), nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"renamed":true`) {
		t.Fatalf("write right: rename = %d %s", w.Code, w.Body.String())
	}
	// The owner's computer sees the phone's rename: one record.
	if w := do(list, ownerCookie, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Phone title") {
		t.Fatalf("owner list after phone rename = %d %s", w.Code, w.Body.String())
	}

	// The page is told the rights in the answers it already gets; it never
	// guesses from the device.
	rights := func(path string, cookie *http.Cookie) string {
		t.Helper()
		w := do(action{method: "GET", path: path}, cookie, nil)
		var got struct {
			Read  *bool `json:"chat_read"`
			Write *bool `json:"chat_write"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Read == nil || got.Write == nil {
			t.Fatalf("%s = %d %s", path, w.Code, w.Body.String())
		}
		return fmt.Sprint(*got.Read, *got.Write)
	}
	for _, c := range []struct {
		name   string
		cookie *http.Cookie
		want   string
	}{
		{"owner", ownerCookie, "true true"},
		{"phone read", mint("dev-view-ro", "", read), "true false"},
		{"phone read+write", mint("dev-view-rw", "", both), "true true"},
	} {
		for _, path := range []string{"/api/today/chat/messages", "/api/today/conversations"} {
			if got := rights(path, c.cookie); got != c.want {
				t.Fatalf("%s: %s rights = %s, want %s", c.name, path, got, c.want)
			}
		}
	}
	if got := rights("/api/today/chat/messages", mint("dev-view-none", "", append(append([]string{}, base...), "today.chat.write"))); got != "false false" {
		t.Fatalf("phone without read: rights = %s", got)
	}

	// Conversations tells the page whether the caller is a paired phone (so
	// Messages keeps the phone poll bound without guessing), and chat rights
	// never grant Team access.
	for _, c := range []struct {
		name   string
		cookie *http.Cookie
		phone  bool
	}{
		{"owner", ownerCookie, false},
		{"phone", mint("dev-phone-flag", "", both), true},
	} {
		w := do(list, c.cookie, nil)
		var got struct {
			Phone *bool `json:"phone"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Phone == nil || *got.Phone != c.phone {
			t.Fatalf("%s: conversations phone = %d %s (want %v)", c.name, w.Code, w.Body.String(), c.phone)
		}
	}
	if w := do(action{method: "GET", path: "/api/team"}, mint("dev-chat-no-team", "", both), nil); w.Code != http.StatusForbidden {
		t.Fatalf("chat rights must not grant /api/team: got %d %s", w.Code, w.Body.String())
	}
}
