//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// The browser sees ordinary names, not the routing values checked at the server.
type chatAction struct {
	Seat, Text, ID, Name, Project, Sprint, Task string
	Unattended                                  bool
}
type firstVisit struct {
	sync.Mutex
	starts, posts, assignments []chatAction
	failed, unassigned         bool
	startGate                  <-chan struct{}
	projects                   string // a fixed answer, when set
}

func visitChat(t *testing.T) (context.Context, *firstVisit) {
	return visitRoster(t, true, true, false, false)
}
func visitRoster(t *testing.T, manager, supervisor, busy, unassigned bool) (context.Context, *firstVisit) {
	return visitRosterDevice(t, manager, supervisor, busy, unassigned, false)
}

func visitRosterDevice(t *testing.T, manager, supervisor, busy, unassigned, phone bool) (context.Context, *firstVisit) {
	f := &firstVisit{unassigned: unassigned}
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/team" && !strings.HasPrefix(r.URL.Path, "/api/today/chat/") {
				next.ServeHTTP(w, r)
				return
			}
			f.Lock()
			defer f.Unlock()
			encode := func(v any) { w.Header().Set("Content-Type", "application/json"); json.NewEncoder(w).Encode(v) }
			read := func() chatAction {
				var a chatAction
				if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
					t.Error(err)
				}
				return a
			}
			switch r.URL.Path {
			case "/api/team":
				members := []any{map[string]any{"agent_key": "key-yara", "name": "yara", "nick": "Yara", "working": busy, "task": "Check inventory"}, map[string]string{"agent_key": "key-maya", "name": "maya", "nick": "Maya"}}
				if busy {
					for i := 0; i < 18; i++ {
						name := fmt.Sprintf("Worker %02d", i)
						members = append(members, map[string]string{"name": name, "nick": name})
					}
				}
				encode(map[string]any{"members": members})
			case "/api/today/chat/projects":
				if f.projects != "" {
					if f.projects[0] == '{' {
						w.WriteHeader(503)
					}
					w.Write([]byte(f.projects))
					return
				}
				encode([]any{
					map[string]any{"id": "garden", "number": 986, "name": "Garden", "goal": strings.Repeat("Choose seasonal flowers for the city park. ", 5)},
					map[string]any{"id": "orchard", "number": 984, "name": "Orchard"},
					map[string]any{"id": "beta", "name": "Orchard"},
					map[string]any{"id": "alpha", "name": "Garden", "main": true},
				})
			case "/api/today/chat/session":
				a := read()
				f.starts = append(f.starts, a)
				if f.startGate != nil {
					select {
					case <-f.startGate:
					case <-r.Context().Done():
						return
					}
				}
				if f.failed {
					w.WriteHeader(503)
					encode(map[string]string{"error": "No capacity."})
					return
				}
				result := map[string]string{"seat": "member:yara"}
				if a.Sprint == "garden" {
					result["intro"] = "Sprint 986 · Garden\nRead the card with bashy sprint show 986.\n\n"
				}
				encode(result)
			case "/api/today/chat/messages":
				if r.Method == "POST" {
					f.posts = append(f.posts, read())
					encode(map[string]bool{"ok": true})
					return
				}
				seats := []map[string]any{{"id": "assistant", "live": true, "name": "Silas"}, {"id": "manager:11", "live": manager, "agent_key": "key-maya", "name": "maya", "task": "Garden plan"}, {"id": "supervisor:12", "live": supervisor, "agent_key": "key-maya", "name": "maya", "task": "Seeds"}}
				if len(f.assignments) > 0 {
					a := f.assignments[len(f.assignments)-1]
					seats[0] = map[string]any{"id": "assistant", "name": a.Name, "agent_key": "key-" + a.Name, "live": true}
				}
				if len(f.starts) > 0 && !f.failed {
					seats = append(seats, map[string]any{"id": "member:yara", "live": true, "name": "yara"})
				}
				messages := []map[string]string{{"role": "assistant", "text": "Good morning"}, {"role": "agent", "seat": "supervisor:12", "text": "Seeds ready", "update_id": "update.seed"}}
				for _, a := range f.posts {
					if a.Seat == "update.seed" {
						messages = append(messages, map[string]string{"role": "owner", "text": a.Text, "seat": "supervisor:12", "recipient": "supervisor:12"})
						continue
					}
					messages = append(messages, map[string]string{"role": "owner", "text": a.Text, "seat": a.Seat}, map[string]string{"role": "agent", "text": "Received " + a.Text, "seat": a.Seat})
				}
				encode(map[string]any{"phone": phone, "needs_assistant": f.unassigned, "can_start": true, "assistant_name": "Silas", "seats": seats, "messages": messages})
			default:
				http.NotFound(w, r)
			}
		})
	}
	base, ctx, _ := todayDOMEnv(t, "<p>Today</p>", wrap)
	ready, width, height := "Good morning", int64(800), int64(600)
	if unassigned {
		// The list opens while the page loads. Side by side nothing scrolls
		// then, so the first click cannot land in the feed's frame.
		ready, width, height = "Choose an agent", 1250, 844
	}
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(width, height), chromedp.Navigate(base+"/today/"), seeChat(ready)); err != nil {
		t.Fatal(err)
	}
	return ctx, f
}
func useChat(t *testing.T, ctx context.Context, steps ...chromedp.Action) {
	t.Helper()
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := chromedp.Run(c, steps...); err != nil {
		var text string
		chromedp.Run(ctx, chromedp.Text("body", &text, chromedp.ByQuery))
		t.Fatalf("%v: %.450s", err, text)
	}
}
func seeChat(text string) chromedp.Action {
	b, _ := json.Marshal(text)
	return chromedp.Poll("document.body.innerText.includes("+string(b)+")", nil, chromedp.WithPollingTimeout(5*time.Second))
}

// clickStill clicks once the target has been the same element in the same place for a moment. A page that
// just opened still fills in, and a click aimed at the old place hits what is
// there now (seen: the target 22 px lower 79 ms after the page started).
func clickStill(sel string) chromedp.Action {
	b, _ := json.Marshal(sel)
	return chromedp.Tasks{
		chromedp.Poll(`(s=>{const n=document.querySelector(s),r=n?.getBoundingClientRect();if(!r?.width)return false;const at=[r.top,r.left].map(Math.round)+"";if(window.stillAt!==at||window.stillNode!==n){window.stillAt=at;window.stillNode=n;window.stillSince=performance.now();return false}return performance.now()-window.stillSince>200})(`+string(b)+`)`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Click(sel, chromedp.ByQuery),
	}
}
func clickChat(label string) chromedp.Action {
	target := `//button[not(ancestor::*[@hidden]) and contains(.,'` + label + `')]`
	// Right after a scroll or a resize the browser still sends a click to what
	// was at that point before, often the feed's frame. Nobody clicks within
	// that instant, so bring the button into view and let it settle.
	return chromedp.Tasks{chromedp.ScrollIntoView(target, chromedp.BySearch), chromedp.Sleep(60 * time.Millisecond), chromedp.Click(target, chromedp.BySearch)}
}
func typeChat(text string) chromedp.Action {
	return chromedp.SendKeys("#today-chat-input", text, chromedp.ByQuery)
}
func TestTodayAskAssistant(t *testing.T) {
	ctx, f := visitChat(t)
	useChat(t, ctx, typeChat("Hello"), chromedp.KeyEvent(kb.Enter, chromedp.KeyModifiers(input.ModifierShift)), typeChat("How are you?"), chromedp.KeyEvent(kb.Enter), seeChat("Received Hello"))
	f.Lock()
	defer f.Unlock()
	if len(f.posts) != 1 || f.posts[0].Text != "Hello\nHow are you?" || f.posts[0].Seat != "assistant" || f.posts[0].ID == "" {
		t.Fatal(f.posts)
	}
}
func TestTodayReplyAction(t *testing.T) {
	for _, phone := range []bool{false, true} {
		ctx, f := visitRosterDevice(t, true, true, false, false, phone)
		useChat(t, ctx, clickChat("Silas"), clickChat("Garden plan"), seeChat("Seeds ready"))
		useChat(t, ctx, clickStill(".tc-msg-retry"), seeChat("Reply to Maya ×"))
		useChat(t, ctx, typeChat("continue"), chromedp.KeyEvent(kb.Enter), seeChat("To supervisor:12"))
		f.Lock()
		if len(f.posts) != 1 || f.posts[0].Seat != "update.seed" || f.posts[0].Text != "continue" {
			t.Error(f.posts)
		}
		f.Unlock()
	}
}
func TestTodayWriteManager(t *testing.T) {
	ctx, f := visitChat(t)
	useChat(t, ctx, typeChat("Later"), clickChat("Silas"), seeChat("runs: Garden plan"),
		chromedp.Poll(`Array.from(document.querySelectorAll('button strong')).filter(e=>e.offsetWidth).map(e=>e.innerText).join(',')==='Silas,Silas,Maya,Yara'`, nil),
		clickChat("Garden plan"), seeChat("Seeds ready"), typeChat("Update?"), clickChat("Send"), seeChat("Received Update?"),
		clickChat("Maya"), clickChat("Silas"), chromedp.Poll(`document.querySelector('textarea').value==='Later'&&!document.body.innerText.includes('Seeds ready')&&!document.body.innerText.includes('Update?')`, nil))
	f.Lock()
	defer f.Unlock()
	if len(f.posts) != 1 || f.posts[0].Seat != "manager:11" {
		t.Fatal(f.posts)
	}
}
func TestTodayStartAgent(t *testing.T) {
	ctx, f := visitChat(t)
	useChat(t, ctx, clickChat("Silas"), clickChat("Yara"), seeChat("Start and send"),
		chromedp.Focus("select[aria-label=Folder]", chromedp.ByQuery), chromedp.KeyEvent("O"), chromedp.KeyEvent(kb.Tab),
		typeChat("Check soil"), chromedp.KeyEvent(kb.Enter), seeChat("Received Check soil"))
	f.Lock()
	defer f.Unlock()
	if len(f.starts) != 1 || f.starts[0].Name != "yara" || f.starts[0].Unattended || f.starts[0].Project != "beta" || len(f.posts) != 1 || f.posts[0].Text != "Check soil" || f.posts[0].Seat != "member:yara" {
		t.Fatal(f.starts, f.posts)
	}
}

func TestTodayChatPreparation(t *testing.T) {
	for _, width := range []int64{390, 1200} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			ctx, f := visitRosterDevice(t, true, true, false, false, width == 390)
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			defer release()
			f.Lock()
			f.startGate = gate
			f.failed = true
			f.Unlock()
			useChat(t, ctx, chromedp.EmulateViewport(width, 844), clickChat("Silas"), clickChat("Yara"),
				seeChat("Start and send"), typeChat("Keep this"), clickChat("Start and send"),
				seeChat("Preparing the chat for the first time, this can take a little while"))
			release()
			useChat(t, ctx, seeChat("No capacity."), chromedp.Poll(`document.querySelector("textarea").value==="Keep this"&&!document.body.innerText.includes("Preparing the chat")`, nil))
		})
	}
}

func TestTodayStartFailure(t *testing.T) {
	ctx, f := visitChat(t)
	f.Lock()
	f.failed = true
	f.Unlock()
	useChat(t, ctx, clickChat("Silas"), clickChat("Yara"), seeChat("May work without asking me first"), typeChat("Keep this"), clickChat("Start and send"), seeChat("No capacity."),
		chromedp.Poll(`document.querySelector("textarea").value==="Keep this"&&Array.from(document.links).some(a=>a.offsetWidth&&a.innerText==='Team')`, nil))
	f.Lock()
	if len(f.posts) > 0 || len(f.starts) != 1 {
		t.Error(f.posts, f.starts)
	}
	f.failed = false
	f.Unlock()
	useChat(t, ctx, clickChat("Start and send"), seeChat("Received Keep this"))
	f.Lock()
	defer f.Unlock()
	if len(f.posts) != 1 || len(f.starts) != 2 {
		t.Error(f.posts, f.starts)
	}
}

func TestTodaySeatAvailability(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(fmt.Sprint(live), func(t *testing.T) {
			ctx, f := visitRoster(t, false, live, false, false)
			useChat(t, ctx, clickChat("Silas"), clickChat("Garden plan"))
			seat := "manager:11"
			if live {
				seat = "supervisor:12"
				useChat(t, ctx, seeChat("ready"))
			} else {
				useChat(t, ctx, seeChat("not running"), seeChat("Maya's session has ended. Your message waits for the next one."))
			}
			useChat(t, ctx, typeChat("When ready"), clickChat("Send"), seeChat("Received When ready"))
			f.Lock()
			defer f.Unlock()
			if len(f.posts) != 1 || f.posts[0].Seat != seat || len(f.starts) != 0 {
				t.Fatal(f.posts, f.starts)
			}
		})
	}
}
func TestTodayBusyMember(t *testing.T) {
	ctx, _ := visitRoster(t, true, true, true, false)
	useChat(t, ctx, clickChat("Silas"), clickChat("Yara"), seeChat("Yara is busy with other work: Check inventory."), chromedp.Poll("!document.querySelector('#today-chat-send').offsetWidth", nil))
	// A team without an assistant must use the same busy state.
	ctx, _ = visitRoster(t, true, true, true, true)
	useChat(t, ctx, seeChat("busy"), clickChat("Yara"), seeChat("Yara is busy with other work: Check inventory."), chromedp.Poll("!document.querySelector('#today-chat-send').offsetWidth", nil))
}
func TestTodayLargeList(t *testing.T) {
	ctx, f := visitRoster(t, true, true, true, false)
	useChat(t, ctx, clickChat("Silas"), seeChat("your assistant"), chromedp.Poll(`document.querySelectorAll('.tc-agent').length===21&&document.querySelector('.tc-agent[aria-current=true]').innerText.includes('Silas')`, nil),
		chromedp.Evaluate(`(() => {
          const p = document.querySelector('#today-chat-people');
          p.scrollTop = p.scrollHeight;
          window.picker = {row: document.activeElement, top: p.scrollTop, last: p.querySelectorAll("button")[20]};
        })()`, nil))
	// A real poll should refresh the conversation without moving the pointer
	// target or scrolling back to the focused row at the top of the list.
	f.Lock()
	f.posts = append(f.posts, chatAction{Seat: "manager:11", Text: "other agent"}, chatAction{Seat: "assistant", Text: "poll complete"})
	f.Unlock()
	var steady bool
	useChat(t, ctx, seeChat("Received poll complete"), chromedp.Evaluate(`
        picker.top > 0 && picker.row === document.activeElement && picker.last.isConnected &&
        picker.row.parentElement.scrollTop === picker.top`, &steady))
	if !steady {
		t.Fatal("a chat poll replaced the open picker or moved its scroll position")
	}
	useChat(t, ctx, chromedp.KeyEvent(kb.Escape), clickChat("Silas"),
		chromedp.Poll(`!!document.querySelector('#today-chat-people .tc-unread')`, nil),
		chromedp.KeyEvent("w"), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(kb.Enter), seeChat("Write to Worker 01 below."), clickChat("Worker 01"), chromedp.Poll(`document.querySelector('.tc-agent[aria-current=true]').innerText.includes('Worker 01')`, nil))
}

func TestTodayNoAssistantStart(t *testing.T) {
	ctx, f := visitRoster(t, true, true, false, true)
	useChat(t, ctx, clickChat("Yara"), seeChat("No sprint"), typeChat("Check soil"), clickChat("Start and send"), seeChat("Received Check soil"))
	f.Lock()
	defer f.Unlock()
	if len(f.assignments) != 0 || len(f.starts) != 1 || f.starts[0].Name != "yara" || f.starts[0].Sprint != "" || f.starts[0].Project != "alpha" || len(f.posts) != 1 || f.posts[0].Seat != "member:yara" || f.posts[0].Text != "Check soil" {
		t.Fatal(f.assignments, f.starts, f.posts)
	}
}

// The Team page makes the change; the chat then follows it on its next poll.
func (f *firstVisit) assignOnTeamPage(name string) {
	f.Lock()
	defer f.Unlock()
	f.assignments = append(f.assignments, chatAction{Name: name})
	f.unassigned = false
}

const (
	noAppointInChat = `![...document.querySelectorAll('#today-chat-card button')].some(b=>/my assistant|assign/i.test(b.textContent))`
	teamLinkInList  = `(a=>a&&a.offsetWidth>0&&new URL(a.href).pathname==='/team/'&&a.textContent===%q)(document.querySelector('#today-chat-people .tc-team-link'))`
)

func TestTodayAssistantMenu(t *testing.T) {
	ctx, f := visitRoster(t, true, true, false, true)
	useChat(t, ctx, seeChat("Choose an agent to talk to."), chromedp.Poll(`![...document.querySelectorAll('.tc-agent')].some(r=>r.innerText.includes('your assistant'))`, nil),
		chromedp.Poll(fmt.Sprintf(teamLinkInList, "Choose your assistant"), nil, chromedp.WithPollingTimeout(5*time.Second)),
		clickChat("Yara"), seeChat("Start and send"), clickChat("Yara"), chromedp.Poll(noAppointInChat, nil))
	f.assignOnTeamPage("yara")
	useChat(t, ctx, chromedp.Reload(), seeChat("Good morning"), chromedp.Click("#today-chat-agent", chromedp.ByQuery), seeChat("your assistant"),
		chromedp.Poll(`document.querySelector('.tc-agent').innerText.includes('Yara')`, nil))
	f.Lock()
	defer f.Unlock()
	if len(f.assignments) != 1 || len(f.starts)+len(f.posts) != 0 {
		t.Fatal(f.assignments, f.starts, f.posts)
	}
}

// In a short window the whole list opens in sight, not only its first row.
func TestTodayAgentListOpensInSight(t *testing.T) {
	ctx, _ := visitChat(t)
	useChat(t, ctx, chromedp.EmulateViewport(390, 413), layoutWait("chat.getBoundingClientRect().top>page.getBoundingClientRect().bottom"), chromedp.Sleep(100*time.Millisecond), chromedp.Evaluate("scrollTo(0,0)", nil), chromedp.Evaluate("document.querySelector('#today-chat-agent').click()", nil),
		chromedp.Poll(`(()=>{const r=document.querySelector('#today-chat-people').getBoundingClientRect();return r.height>0&&r.top>=-1&&r.bottom<=innerHeight+1})()`, nil, chromedp.WithPollingTimeout(3*time.Second)))
}

func TestTodayAssistantChange(t *testing.T) {
	ctx, f := visitChat(t)
	useChat(t, ctx, clickChat("Silas"), clickChat("Garden plan"),
		// The chat's own button carries Maya's name too, so this opens the list.
		clickChat("Maya"), chromedp.Poll(noAppointInChat, nil),
		chromedp.Poll(fmt.Sprintf(teamLinkInList, "Change your assistant"), nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Poll(`document.querySelector('.tc-team-link').previousElementSibling.innerText.includes('your assistant')`, nil))
	f.Lock()
	asked := len(f.assignments)
	f.Unlock()
	if asked != 0 {
		t.Fatal("choosing a member in the chat changed the assistant")
	}
	f.assignOnTeamPage("maya")
	useChat(t, ctx, chromedp.Reload(), seeChat("Good morning"), chromedp.Click("#today-chat-agent", chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('.tc-agent')?.textContent.includes('your assistant')&&document.querySelector('.tc-agent strong').textContent==='Maya'`, nil))
}

func TestTodaySprintPicker(t *testing.T) {
	ctx, f := visitChat(t)
	useChat(t, ctx, chromedp.EmulateViewport(390, 844), clickChat("Silas"), clickChat("Yara"), seeChat("Your message starts a session"),
		clickChat("No sprint"), seeChat("986 · Garden"), seeChat("984 · Orchard"),
		chromedp.Poll(`(()=>{
 const rows=Array.from(document.querySelectorAll('#today-chat-people button')),goal=rows[1]?.querySelector('small');
 return goal&&goal.title===goal.textContent&&goal.scrollWidth>goal.clientWidth&&getComputedStyle(goal).textOverflow==='ellipsis'&&!rows[2].querySelector("small")&&rows[0].innerText.includes("No sprint")
 })()`, nil),
		chromedp.KeyEvent("984"), chromedp.Poll(`!document.body.innerText.includes("986 · Garden")&&document.body.innerText.includes("984 · Orchard")`, nil), chromedp.KeyEvent(kb.Escape),
		clickChat("No sprint"), chromedp.KeyEvent("seasonal flowers"), chromedp.KeyEvent(kb.ArrowDown), chromedp.KeyEvent(kb.Enter), seeChat("986 · Garden"), chromedp.Poll("!document.querySelector('select[aria-label=Folder]').offsetWidth", nil),
		clickChat("Yara"), clickChat("Silas"), clickChat("Silas"), clickChat("Yara"), seeChat("986 · Garden"),
		typeChat("Check soil"), chromedp.KeyEvent(kb.Enter), seeChat("bashy sprint show 986"), seeChat("Check soil"))
	f.Lock()
	defer f.Unlock()
	if len(f.starts) != 1 || f.starts[0].Sprint != "garden" || f.starts[0].Project != "" || len(f.posts) != 1 || !strings.HasSuffix(f.posts[0].Text, "\n\nCheck soil") || !strings.Contains(f.posts[0].Text, "986 · Garden") {
		t.Fatal(f.starts, f.posts)
	}
}

func TestTodayNewWork(t *testing.T) {
	ctx, f := visitChat(t)
	useChat(t, ctx, clickChat("Silas"), clickChat("Yara"), seeChat("Your message starts a session"), clickChat("No sprint"),
		chromedp.KeyEvent("no matches"), chromedp.KeyEvent(kb.Enter),
		chromedp.Poll(`document.querySelector('select[aria-label=Folder]').value==='alpha'`, nil),
		chromedp.Focus("select[aria-label=Folder]", chromedp.ByQuery), chromedp.KeyEvent("O"), chromedp.KeyEvent(kb.Tab),
		typeChat("Fresh idea"), clickChat("Start and send"), seeChat("Received Fresh idea"))
	f.Lock()
	defer f.Unlock()
	if len(f.starts) != 1 || f.starts[0].Sprint != "" || f.starts[0].Project != "beta" || len(f.posts) != 1 || f.posts[0].Text != "Fresh idea" {
		t.Fatal(f.starts, f.posts)
	}
}

// A computer with no sprint and no project folder can still chat: the page
// asks for nothing and the computer picks the place.
func TestTodayChatWithoutSprint(t *testing.T) {
	for _, answer := range []string{`[]`, `{"error":"Could not read the sprint board."}`} {
		ctx, f := visitChat(t)
		f.Lock()
		f.projects = answer
		f.Unlock()
		useChat(t, ctx, clickChat("Silas"), clickChat("Yara"), seeChat("No sprint"), typeChat("Hello"), chromedp.KeyEvent(kb.Enter), seeChat("Received Hello"))
		f.Lock()
		if len(f.starts) != 1 || f.starts[0].Sprint != "" || f.starts[0].Project != "" || len(f.posts) != 1 {
			t.Errorf("%s: %v %v", answer, f.starts, f.posts)
		}
		f.Unlock()
	}
}
