// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 8c3ab167de1b part 1 (A-273): the list says which conversations are
// unread; opening one on the paired phone (read right is enough) clears it
// on the owner's computer too, because the mark is kept on the server. A
// phone without the right, another person and a foreign Origin mark nothing.
func TestConversationUnread(t *testing.T) {
	isolateNeedsStore(t)
	h, s, ownerCookie := newTodayChatTestServer(t)
	conversationStore(t)
	const host, origin = "127.0.0.1:8080", "http://127.0.0.1:8080"
	if s.pairing == nil {
		s.pairing = newPairStore(filepath.Join(t.TempDir(), "pair.json"))
	}
	mint := func(id string, scopes []string) *http.Cookie {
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
	base := append([]string{"today"}, defaultDeviceScope...)
	do := func(method, path, body string, cookie *http.Cookie, hdr ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		r.RemoteAddr, r.Host = "127.0.0.1:5555", host
		r.Header.Set("Origin", origin)
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	unread := func() bool {
		t.Helper()
		w := do("GET", "/api/today/conversations", "", ownerCookie)
		if w.Code != http.StatusOK {
			t.Fatalf("list = %d %s", w.Code, w.Body.String())
		}
		b := w.Body.String()
		i := strings.Index(b, `"id":"direct:key-ada"`)
		if i < 0 {
			t.Fatalf("list lacks the direct chat: %s", b)
		}
		end := strings.Index(b[i:], "}")
		return strings.Contains(b[i:i+end], `"unread":true`)
	}
	if !unread() {
		t.Fatal("an answer the owner has not opened is not unread")
	}
	mark := `{"id":"direct:key-ada"}`
	other, _ := s.sessions.Mint("mallory")
	for name, w := range map[string]*httptest.ResponseRecorder{
		"paired, no right": do("POST", "/api/today/conversations/read", mark, mint("dev-none", base)),
		"another person":   do("POST", "/api/today/conversations/read", mark, &http.Cookie{Name: sessionCookie, Value: other}),
		"foreign origin":   do("POST", "/api/today/conversations/read", mark, ownerCookie, "Origin", "https://evil.example"),
		"agent, no cookie": do("POST", "/api/today/conversations/read", mark, nil),
		"another's room":   do("POST", "/api/today/conversations/read", `{"id":"group:g-mallory"}`, ownerCookie),
	} {
		if w.Code < 400 {
			t.Errorf("%s marked: %d %s", name, w.Code, w.Body.String())
		}
	}
	if !unread() {
		t.Fatal("a refused caller cleared the mark")
	}
	phone := mint("dev-read", append(base, scopeTodayChatRead))
	if w := do("POST", "/api/today/conversations/read", mark, phone); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"unread":false`) {
		t.Fatalf("phone mark = %d %s", w.Code, w.Body.String())
	}
	if unread() {
		t.Fatal("opened on the phone, still unread on the computer")
	}
}
