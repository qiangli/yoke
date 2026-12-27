//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// Unsent words survive leaving the page: another tab of the console, a reload
// or the back button. They belong to one agent and go away once sent.
func TestTodayKeepsUnsentText(t *testing.T) {
	var sent atomic.Int32
	base, ctx, _ := todayDOMEnv(t, "<p>Feed</p>", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/elsewhere":
				w.Header().Set("Content-Type", "text/html")
				w.Write([]byte("<p>Another page</p>"))
			case strings.HasPrefix(r.URL.Path, "/api/today/chat/") && r.Method == http.MethodPost:
				sent.Add(1)
				json.NewEncoder(w).Encode(map[string]any{"ok": true})
			case r.URL.Path == "/api/today/chat/messages":
				json.NewEncoder(w).Encode(map[string]any{"seats": []any{
					map[string]any{"id": "manager:1", "agent_key": "one", "name": "Ada", "live": true},
					map[string]any{"id": "manager:2", "agent_key": "two", "name": "Ben", "live": true},
				}, "messages": []map[string]string{{"role": "agent", "agent_key": "one", "text": "From Ada"}, {"role": "agent", "agent_key": "two", "text": "From Ben"}}})
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	holds := func(text string) chromedp.Action {
		b, _ := json.Marshal(text)
		return chromedp.Poll(`document.querySelector('#today-chat-input')?.value===`+string(b), nil, chromedp.WithPollingTimeout(5*time.Second))
	}
	leave := chromedp.Tasks{chromedp.Navigate(base + "/elsewhere"), seeChat("Another page"), chromedp.Navigate(base + "/today/")}

	// The browser lives as long as the context of its first run.
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/today/")); err != nil {
		t.Fatal(err)
	}
	useChat(t, ctx, seeChat("From Ada"), typeChat("for Ada"), leave, seeChat("From Ada"), holds("for Ada"))
	// The agent being written to comes back with its words; the other keeps its own.
	useChat(t, ctx, clickChat("Ada"), clickChat("Ben"), seeChat("From Ben"), holds(""), typeChat("for Ben"), leave, seeChat("From Ben"), holds("for Ben"))
	useChat(t, ctx, clickChat("Ben"), clickChat("Ada"), seeChat("From Ada"), holds("for Ada"))
	useChat(t, ctx, clickChat("Send"), holds(""),
		chromedp.ActionFunc(func(context.Context) error {
			if sent.Load() != 1 {
				t.Errorf("sent %d messages, want 1", sent.Load())
			}
			return nil
		}),
		leave, seeChat("From Ada"), holds(""))
	// Cleared by hand is cleared.
	useChat(t, ctx, clickChat("Ada"), clickChat("Ben"), holds("for Ben"),
		chromedp.Evaluate(`(()=>{const i=document.querySelector('#today-chat-input');i.value='';i.dispatchEvent(new Event('input',{bubbles:true}))})()`, nil),
		leave, seeChat("From Ada"), holds(""))
}
