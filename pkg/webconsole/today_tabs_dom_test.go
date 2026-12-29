//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/chromedp/chromedp"
)

type tabsFixture struct {
	mu            sync.Mutex
	starts, posts []map[string]any
	live          bool // the assistant's own session
	manager       bool
}

// tabsPage serves an assistant without a session beside a sprint's manager.
func tabsPage(t *testing.T, f *tabsFixture, query string) (string, func(...chromedp.Action)) {
	t.Helper()
	screen := map[string]any{"watch": true, "control": true}
	base, ctx, errs := todayDOMEnv(t, "<p>feed</p>", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Never hold the lock over the page's own stream.
			if r.URL.Path != "/api/team" && !strings.HasPrefix(r.URL.Path, "/api/today/chat/") {
				next.ServeHTTP(w, r)
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			read := func() map[string]any {
				b, _ := io.ReadAll(r.Body)
				var v map[string]any
				_ = json.Unmarshal(b, &v)
				return v
			}
			switch r.URL.Path {
			case "/api/team":
				writeJSON(w, 200, map[string]any{"members": []any{
					map[string]any{"name": "sam-id", "nick": "Sam", "agent_key": "sam-key"},
					map[string]any{"name": "ada-id", "nick": "Ada", "agent_key": "ada-key"},
				}})
			case "/api/today/chat/projects":
				writeJSON(w, 200, []any{map[string]any{"id": "alpha", "name": "Garden", "main": true}})
			case "/api/today/chat/session":
				f.starts = append(f.starts, read())
				f.live = true
				writeJSON(w, 201, map[string]any{"ok": true, "seat": "member:sam-id"})
			case "/api/today/chat/messages":
				if r.Method == http.MethodPost {
					f.posts = append(f.posts, read())
					writeJSON(w, 202, map[string]any{"ok": true})
					return
				}
				sam := map[string]any{"id": "member:sam-id", "name": "sam-id", "agent_key": "sam-key", "live": f.live}
				if f.live {
					sam["session_key"], sam["terminal"] = "sam-launch", screen
				}
				seats := []any{
					map[string]any{"id": "assistant", "name": "Sam", "agent_key": "sam-key", "live": true}, sam,
					map[string]any{"id": "member:ada-id", "name": "ada-id", "agent_key": "ada-key", "live": false},
				}
				if f.manager {
					seats = append(seats, map[string]any{"id": "manager:42", "name": "Mira", "agent_key": "mira-launch", "session_key": "mira-launch", "live": true, "terminal": screen, "task": "Garden plan"})
				}
				writeJSON(w, 200, map[string]any{"can_terminal": true, "can_start": true, "messages": []any{}, "seats": seats})
			default:
				http.NotFound(w, r)
			}
		})
	})
	if err := chromedp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { assertNoJSErrors(t, "chat page", errs()) })
	run := func(steps ...chromedp.Action) { t.Helper(); useChat(t, ctx, steps...) }
	run(terminalProbe(fakeTerminalWire+`window.screenCaps={"watch":true,"control":true}`), chromedp.EmulateViewport(1320, 820), chromedp.Navigate(base+"/today/"+query))
	return base, run
}

// shot saves the page for a person to look at, only when asked to.
func shot(name string) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		dir := os.Getenv("BASHY_TEST_SHOTS")
		if dir == "" {
			return nil
		}
		var png []byte
		if err := chromedp.CaptureScreenshot(&png).Do(ctx); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, name+".png"), png, 0o600)
	})
}

const tabsShow = `(chat,term)=>document.querySelector('#today-chat-chat').getAttribute('aria-pressed')===String(chat)&&document.querySelector('#today-chat-terminal').getAttribute('aria-pressed')===String(term)`

func tabs(chat, term string) chromedp.Action {
	return chromedp.Poll(`(`+tabsShow+`)(`+chat+`,`+term+`)`, nil)
}

// Chat and Terminal stay in place. An assistant without a session says so and
// can be given one, and its terminal is then there.
func TestTodayChatTerminalTabs(t *testing.T) {
	f := &tabsFixture{}
	_, run := tabsPage(t, f, "")
	run(chromedp.WaitVisible("#today-chat-input", chromedp.ByQuery), seeChat("Sam"), tabs("true", "false"),
		chromedp.Click("#today-chat-terminal", chromedp.ByQuery), tabs("false", "true"),
		seeChat("Sam has no running session"), shot("idle"), chromedp.Poll(`!opens.length&&!document.querySelector('#today-chat-form').offsetHeight`, nil),
		chromedp.Click("#today-chat-chat", chromedp.ByQuery), tabs("true", "false"), chromedp.WaitVisible("#today-chat-input", chromedp.ByQuery),
		chromedp.Click("#today-chat-terminal", chromedp.ByQuery), chromedp.Click("#today-chat-start-session", chromedp.ByQuery),
		seeChat("Sam has no session yet."), seeChat("Start and send"), typeChat("Water the garden"), clickChat("Start and send"),
		chromedp.Poll(`document.querySelector('#today-chat-send').textContent==='Send'`, nil),
		chromedp.Click("#today-chat-terminal", chromedp.ByQuery), chromedp.Poll(`opens.join()==="sam-launch"`, nil), tabs("false", "true"))
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.starts) != 1 || f.starts[0]["name"] != "sam-id" || f.starts[0]["unattended"] != false {
		t.Fatalf("starts = %v", f.starts)
	}
	if len(f.posts) != 1 || f.posts[0]["seat"] != "member:sam-id" || f.posts[0]["text"] != "Water the garden" {
		t.Fatalf("posts = %v", f.posts)
	}
}

// A session that ended is no address: its member is offered a new start, and
// changing the agent always goes back to Chat.
func TestTodayEndedMemberCanStart(t *testing.T) {
	_, run := tabsPage(t, &tabsFixture{}, "")
	run(chromedp.WaitVisible("#today-chat-input", chromedp.ByQuery), chromedp.Click("#today-chat-terminal", chromedp.ByQuery), tabs("false", "true"),
		chromedp.Click("#today-chat-agent", chromedp.ByQuery), chromedp.Click("#today-chat-people [data-agent=ada-key]", chromedp.ByQuery),
		tabs("true", "false"), seeChat("Ada is not running. Your message starts a session."), seeChat("Start and send"))
}

func TestTodayOpensManagerSeat(t *testing.T) {
	const at = "?seat=manager%3A42"
	t.Run("live", func(t *testing.T) {
		_, run := tabsPage(t, &tabsFixture{manager: true}, at)
		run(chromedp.Poll(`document.querySelector('#today-chat-title')?.textContent==='Mira'`, nil),
			chromedp.Click("#today-chat-terminal", chromedp.ByQuery), chromedp.Poll(`opens.join()==="mira-launch"`, nil))
	})
	t.Run("none", func(t *testing.T) {
		_, run := tabsPage(t, &tabsFixture{}, at)
		run(seeChat("Sprint 42 has no manager to chat with here."))
	})
	t.Run("other", func(t *testing.T) {
		_, run := tabsPage(t, &tabsFixture{manager: true}, "?seat=session%3Aanything")
		run(chromedp.Poll(`document.querySelector('#today-chat-title')?.textContent==='Sam'`, nil))
	})
}
