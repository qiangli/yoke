// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/meet"
)

// Proves that repeating a chat POST with the same client message id returns
// success without storing the message twice or delivering/steering twice.
func TestTodayChatRepeatedSendIdempotent(t *testing.T) {
	isolateNeedsStore(t)
	h, _, ownerCookie := newTodayChatTestServer(t)
	isolateAssistantMeter(t, t.TempDir())
	liveChatFixture(t, "fake-assistant")

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:5555"
		r.Host = "127.0.0.1:8080"
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		r.AddCookie(ownerCookie)
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	payload := `{"seat":"assistant","id":"retry-id-001","text":"Deliver exactly once"}`
	w1 := doReq(http.MethodPost, "/api/today/chat/messages", payload)
	if w1.Code != http.StatusAccepted {
		t.Fatalf("first POST = %d body=%s", w1.Code, w1.Body.String())
	}
	w2 := doReq(http.MethodPost, "/api/today/chat/messages", payload)
	if w2.Code != http.StatusAccepted {
		t.Fatalf("repeated POST = %d body=%s", w2.Code, w2.Body.String())
	}

	var r1, r2 struct {
		OK bool   `json:"ok"`
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &r1); err != nil || !r1.OK || r1.ID != "retry-id-001" {
		t.Fatalf("first receipt = %s err=%v", w1.Body.String(), err)
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &r2); err != nil || !r2.OK || r2.ID != "retry-id-001" {
		t.Fatalf("second receipt = %s err=%v", w2.Body.String(), err)
	}

	// Delivered to the live agent steer queue exactly once.
	posts, _, _, err := bus.Unseen("chat-steer-fixture", 10)
	if err != nil {
		t.Fatalf("bus.Unseen: %v", err)
	}
	if len(posts) != 1 {
		t.Fatalf("delivered %d times to steer queue, want 1", len(posts))
	}

	// Stored in the meet DM transcript exactly once.
	_, msgs, _, err := meet.AssistantChatMessages(currentOSUser())
	if err != nil {
		t.Fatalf("AssistantChatMessages: %v", err)
	}
	stored := 0
	for _, m := range msgs {
		if m.Role == "owner" && m.Text == "Deliver exactly once" {
			stored++
		}
	}
	if stored != 1 {
		t.Fatalf("stored %d owner messages in DM room, want 1 (all=%+v)", stored, msgs)
	}

	// Exposed by GET /api/today/chat/messages exactly once.
	wg := doReq(http.MethodGet, "/api/today/chat/messages", "")
	if wg.Code != http.StatusOK {
		t.Fatalf("GET = %d body=%s", wg.Code, wg.Body.String())
	}
	var view struct {
		Messages []struct {
			Role string `json:"role"`
			Text string `json:"text"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(wg.Body.Bytes(), &view); err != nil {
		t.Fatalf("GET decode: %v", err)
	}
	shown := 0
	for _, m := range view.Messages {
		if m.Role == "owner" && m.Text == "Deliver exactly once" {
			shown++
		}
	}
	if shown != 1 {
		t.Fatalf("GET returned %d copies of message, want 1", shown)
	}
}
