//go:build verifydom

package webconsole

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/ask"
)

// Side by side, Today fits the window: with a request open at the top, the
// message field and Send are on the screen in a chat with one agent, in a group
// and after "Discuss with", in a desktop window and in a low one. The lines of
// the chat and the requests scroll in their own boxes; the page does not.
//
// On a phone one pane stands above the other and the page scrolls, as the
// chat's own tests have it. There the chat with its field is no higher than the
// window below the top bar, and "Discuss with" brings the field on the screen
// and keeps it there while the requests and the stats fill in.
func TestTodayMessageBoxStaysInView(t *testing.T) {
	for _, size := range []struct {
		name          string
		width, height int64
	}{{"1280x900", 1280, 900}, {"1280x700", 1280, 700}, {"390x844", 390, 844}} {
		t.Run(size.name, func(t *testing.T) { todayFits(t, size.name, size.width, size.height) })
	}
}

func todayFits(t *testing.T, name string, width, height int64) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	r := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Ship the check-in hotfix?",
		Options: []ask.ApprovalOption{{ID: "ship", Name: "Ship now"}, {ID: "hold"}}, Recommend: "ship"})
	srv := newMockChatmailServer()
	srv.seats = append(srv.seats, map[string]any{"id": "manager:1", "agent_key": "key-mgr", "name": "mgr-741", "live": true})
	now := time.Now().UTC()
	at := func(i int) string { return now.Add(time.Duration(i-60) * time.Minute).Format(time.RFC3339) }
	var room []mockRoomEvent
	for i := 0; i < 30; i++ {
		srv.dmMessages = append(srv.dmMessages, map[string]any{"role": "assistant", "seat": "assistant", "agent_key": "key-ada",
			"text": fmt.Sprintf("Ada line %d of the long talk", i), "ts": at(i)})
		room = append(room, mockRoomEvent{Speaker: []string{"ada", "biba"}[i%2], Kind: "turn", Text: fmt.Sprintf("Group line %d of the long talk", i), TS: at(i)})
	}
	srv.rooms["room-fit"] = &mockRoomState{ID: "room-fit", Topic: "Ada and Biba", Human: "person",
		Participants: []string{"ada", "biba"}, ChatTo: []string{"ada", "biba"}, Status: "open"}
	srv.roomOrder = []string{"room-fit"}
	srv.roomEvents["room-fit"] = room
	base, ctx, errs := todayDOMEnv(t, "<p>Feed</p>", func(next http.Handler) http.Handler {
		board := func(req *http.Request) map[string]any {
			v := boardMapThrough(next, req)
			v["can_answer"] = true
			delete(v, "outposts")
			return v
		}
		return srv.wrap(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch {
			case req.URL.Path == "/api/sprint/stream":
				writeStreamSnapshot(w, board(req))
				<-req.Context().Done()
			default:
				next.ServeHTTP(w, req)
			}
		}))
	})
	poll := func(expr string) chromedp.Action {
		return chromedp.Poll(expr, nil, chromedp.WithPollingTimeout(10*time.Second))
	}
	// What a person sees, measured in the page. Nothing is scrolled for them.
	const measure = `const q = s => document.querySelector(s), box = s => q(s)?.getBoundingClientRect() || {top: -1, bottom: -1, height: 0};
		const input = box('#today-chat-input'), send = box('#today-chat-send'), list = q('#today-chat-list'), needs = q('#today-needs');
		const need = box('#today-needs .bd-need'), chat = box('#today-chat-card'), page = document.scrollingElement, bad = [];
		const near = n => Math.round(n);
		const field = () => {
			if (!(input.height > 0 && input.top >= 0 && input.bottom <= innerHeight)) bad.push('the message field is at ' + near(input.top) + '..' + near(input.bottom) + ' of a window ' + innerHeight + ' high');
			if (!(send.height > 0 && send.top >= 0 && send.bottom <= innerHeight)) bad.push('Send is at ' + near(send.top) + '..' + near(send.bottom) + ' of a window ' + innerHeight + ' high');
		};
		if (page.scrollWidth > innerWidth + 1) bad.push('the page is ' + page.scrollWidth + ' wide in a window of ' + innerWidth);
		if (!(input.height > 0 && input.top >= chat.top && input.bottom <= chat.bottom)) bad.push('the message field at ' + near(input.top) + '..' + near(input.bottom) + ' is not in the chat at ' + near(chat.top) + '..' + near(chat.bottom));
		if (list.clientHeight < 64) bad.push('the chat lines have ' + list.clientHeight + ' px');
		// A talk that has just begun has no lines yet.
		if (!['auto', 'scroll'].includes(getComputedStyle(list).overflowY) || (list.children.length > 9 && list.scrollHeight <= list.clientHeight + 1)) bad.push('the chat lines do not scroll in their box: ' + list.scrollHeight + ' in ' + list.clientHeight);
		`
	look := func(mode string) string {
		if width <= 900 {
			then := ""
			if mode == "discuss" {
				then = "field();"
			}
			return `(() => {` + measure + then + `
				const room = innerHeight - box('#bar').height;
				if (chat.height > room + 1) bad.push('the chat is ' + near(chat.height) + ' high, the window below the top bar ' + near(room));
				return bad.join('; ');
			})()`
		}
		return `(() => {` + measure + `field();
			if (page.scrollHeight > innerHeight + 1 || scrollY !== 0) bad.push('the page scrolls: ' + page.scrollHeight + ' high in a window of ' + innerHeight + ', now at ' + near(scrollY));
			if (!(need.height > 0 && need.top >= 0 && need.top < innerHeight)) bad.push('the open request starts at ' + near(need.top));
			if (needs.scrollHeight > needs.clientHeight + 1 && !['auto', 'scroll'].includes(getComputedStyle(needs).overflowY)) bad.push('the requests are cut and do not scroll');
			const foot = box('#app-foot');
			if (foot.height > 0 && chat.bottom > foot.top + 1) bad.push('the chat ends at ' + near(chat.bottom) + ', over the line at the foot from ' + near(foot.top));
			return bad.join('; ');
		})()`
	}
	shot := func(mode string) {
		var buf []byte
		if dir := os.Getenv("BASHY_TEST_SHOTS"); dir != "" && chromedp.Run(ctx, chromedp.CaptureScreenshot(&buf)) == nil {
			_ = os.WriteFile(filepath.Join(dir, "fit-"+name+"-"+mode+".png"), buf, 0o644)
		}
	}
	check := func(mode string, steps ...chromedp.Action) {
		t.Helper()
		var bad string
		// The request and the stats fill in after the chat; look when they have.
		steps = append(steps, poll(`!!document.querySelector('#today-needs .bd-need')?.getClientRects().length`),
			chromedp.Sleep(time.Second), layoutStill("#today-chat-form"), chromedp.Evaluate(look(mode), &bad))
		if err := chromedp.Run(ctx, steps...); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		shot(mode)
		if bad != "" {
			t.Errorf("%s at %s: %s", mode, name, bad)
		}
	}
	reference := `About your request "Ship the check-in hotfix?" (#` + r.ID[:8] + `): `
	quoted, _ := json.Marshal(reference)
	check("one agent", chromedp.EmulateViewport(width, height), chromedp.Navigate(base+"/today/"),
		chromedp.WaitVisible(`#today-chat-input`, chromedp.ByQuery), seeChat("Ada line 29"))
	check("group", clickStill("#today-chat-agent"), clickStill(".tc-room-row[data-room='room-fit']"), seeChat("Group line 29"))
	check("discuss", clickStill(`#today-needs .discuss`),
		poll(`document.querySelector('#today-chat-input')?.value === `+string(quoted)),
		poll(`document.querySelector('#today-chat-agent').innerText.includes('mgr-741')`))
	assertNoJSErrors(t, "today fits "+name, errs())
}
