//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestTodayLiveFollowUp(t *testing.T) {
	var ready atomic.Bool
	base, ctx, _ := todayDOMEnv(t, "<p>Feed</p>", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/today/chat/messages" {
				next.ServeHTTP(w, r)
				return
			}
			messages := []map[string]string{{"role": "agent", "agent_key": "one", "text": "Beginning"}}
			if ready.Load() {
				messages = append(messages, map[string]string{"role": "agent", "agent_key": "two", "text": "Other update"}, map[string]string{"role": "agent", "agent_key": "one", "text": "Finished"})
			}
			json.NewEncoder(w).Encode(map[string]any{"seats": []any{
				map[string]any{"id": "manager:1", "agent_key": "one", "name": "Ada", "live": true},
				map[string]any{"id": "manager:2", "agent_key": "two", "name": "Ben", "live": true},
			}, "messages": messages})
		})
	})
	useChat(t, ctx, chromedp.Navigate(base+"/today/"), seeChat("Beginning"),
		chromedp.ActionFunc(func(context.Context) error { ready.Store(true); return nil }),
		chromedp.Poll(`Array.from(document.querySelectorAll('.tc-msg:not(.tc-owner)'),e=>e.textContent).join('|')==='Beginning|Finished'`, nil, chromedp.WithPollingTimeout(8*time.Second)),
		clickChat("Ada"), seeChat("Unread"), clickChat("Ben"), seeChat("Other update"), clickChat("Ben"),
		chromedp.Poll(`!document.querySelector('#today-chat-people').textContent.includes('Unread')`, nil),
		chromedp.Reload(), seeChat("Beginning"), chromedp.Poll(`Array.from(document.querySelectorAll('.tc-msg'),e=>e.textContent).join('|')==='Beginning|Finished'`, nil))
}
