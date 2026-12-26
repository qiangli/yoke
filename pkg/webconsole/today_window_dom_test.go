//go:build verifydom

package webconsole

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestTodayWindowChooser(t *testing.T) {
	base, ctx, _ := todayDOMEnv(t, "<p>Feed</p>", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/team":
				json.NewEncoder(w).Encode(map[string]any{"members": []any{map[string]string{"agent_key": "team", "name": "reviewer", "nick": "Claude"}}})
			case "/api/today/chat/messages":
				if r.Method != "GET" {
					t.Error("unexpected send")
				}
				json.NewEncoder(w).Encode(map[string]any{"needs_assistant": true, "can_start": true, "seats": []any{
					map[string]any{"id": "session:one", "agent_key": "one", "name": "Claude", "live": false, "context": "Garden · started 18:12", "stopped": "stopped: plan limit until 19:15"},
					map[string]any{"id": "supervisor:8", "agent_key": "two", "session_key": "two", "role_key": "team", "name": "Claude", "live": true, "context": "Sprint 8 · started 18:13"},
					map[string]any{"id": "session:three", "agent_key": "three", "name": "Claude", "live": true, "context": "Calendar · started 18:14"},
				}, "messages": []any{
					map[string]any{"role": "owner", "seat": "session:one", "agent_key": "one", "text": "First conversation", "status": "delivered"},
					map[string]any{"role": "owner", "seat": "supervisor:8", "agent_key": "two", "text": "Second conversation", "status": "waiting"},
				}})
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	useChat(t, ctx, chromedp.Navigate(base+"/today/"), seeChat("Garden · started 18:12"), seeChat("Sprint 8"), seeChat("The feed"), seeChat("ready"), seeChat("working"),
		chromedp.Poll("document.querySelectorAll('#today-chat-people button').length===3 && document.querySelector('#today-chat-people button:last-of-type').dataset.agent === 'one'", nil),
		clickChat("Garden"), seeChat("First conversation"), seeChat("stopped: plan limit until 19:15"), chromedp.Poll("document.querySelector('#today-chat-form').hidden && !document.body.innerText.includes('Second conversation')", nil),
		clickChat("Claude"), clickChat("Sprint 8"), seeChat("Second conversation"), chromedp.Poll("!document.querySelector('#today-chat-form').hidden && !document.body.innerText.includes('First conversation')", nil))
}

func TestTodayLimitRetryBrowser(t *testing.T) {
	base, ctx, _ := todayDOMEnv(t, "<p>Feed</p>", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/today/chat/messages" {
				json.NewEncoder(w).Encode(map[string]any{"phone": true, "seats": []any{
					map[string]any{"id": "session:retry", "name": "Ada", "live": true, "notice": "plan limit reached earlier, may work again"},
				}, "messages": []any{map[string]any{"role": "owner", "seat": "session:retry", "text": "again", "delivery": "Delivery unconfirmed"}}})
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	useChat(t, ctx, chromedp.Navigate(base+"/today/"), seeChat("Delivery unconfirmed"), chromedp.WaitVisible("#today-chat-input", chromedp.ByQuery), seeChat("plan limit reached earlier, may work again"), clickChat("Ada"), chromedp.Poll("document.querySelector('#today-chat-people').innerText.includes('plan limit reached earlier, may work again')", nil))
}
