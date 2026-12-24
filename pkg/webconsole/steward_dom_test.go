//go:build verifydom && meetspa

package webconsole

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/board"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/hostauth"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
)

type runningSteward struct{ dashboardSteward }

func (*runningSteward) Status(context.Context) (meet.StewardStatus, error) {
	return meet.StewardStatus{Running: true, Seat: "live", Agent: "planner",
		Agents: []meet.StewardAgentOption{{Name: "planner", Tool: "claude", Model: "opus5", Band: 3, Current: true}}}, nil
}

// Open the tray's actual Steward app. Capture and control files take the
// place of vendor PTYs, so the real console sockets and steer endpoint run.
func TestDOMStewardDashboard(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	for id, tool := range map[string]string{"instance:demo": "claude", "weave-7-123": "codex"} {
		card := room.Card{ID: id, Tool: tool, PID: os.Getpid(), Cols: 80, Rows: 24,
			LogPath: filepath.Join(home, tool+".log"), CtlSock: filepath.Join(home, tool+".ctl")}
		if err := os.WriteFile(card.LogPath, []byte(tool+" ready\r\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(card.CtlSock, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := room.Join(card); err != nil {
			t.Fatal(err)
		}
	}
	// Deliberately different from the quota rows. The readings must come from
	// the file records, while the vendor table continues to show local data.
	snapshot := map[string]any{
		"gauges": []map[string]any{
			{"id": "utilization", "cue": "speed", "label": "Agents", "value": 70, "unit": "%", "detail": "utilization", "level": "ok"},
			{"id": "cpu", "cue": "revs", "label": "CPU", "value": nil, "unit": "%", "detail": "resources", "level": "ok"},
			{"id": "memory", "cue": "temperature", "label": "Memory free", "value": 25, "unit": "%", "text": "2 GiB free", "detail": "resources", "level": "warning"},
			{"id": "disk", "cue": "disk", "label": "Disk free", "value": 50, "unit": "%", "text": "8 GiB free", "detail": "resources", "level": "ok"},
			{"id": "fuel", "cue": "fuel", "label": "Quota left", "value": 37, "unit": "%", "detail": "quota", "level": "ok"},
			{"id": "resources", "cue": "alarm", "label": "Pressure", "value": 1, "detail": "resources", "level": "warning"},
			{"id": "throttled", "cue": "alarm", "label": "Throttled", "value": 1, "detail": "quota", "level": "warning"},
			{"id": "review", "cue": "review", "label": "Waiting for review", "value": 1, "text": "oldest 2m", "detail": "work", "level": "notice"},
			{"id": "blocked", "cue": "alarm", "label": "Blocked", "value": 1, "detail": "work", "level": "alert"},
			{"id": "owner", "cue": "alarm", "label": "Waiting for you", "value": 1, "detail": "needs", "level": "alert"},
			{"id": "failed", "cue": "alarm", "label": "Failed commands", "value": 1, "detail": "trip", "level": "warning"},
			{"id": "duties", "cue": "alarm", "label": "Failed duties", "value": 1, "detail": "steward", "level": "warning"},
			{"id": "runs", "cue": "alarm", "label": "Blocked or stale runs", "value": 1, "detail": "runs", "level": "alert"},
		},
		"panels": []board.PanelView{
			{ID: "resources", Title: "Resources", Columns: []string{"subsystem", "pressure"}, Rows: [][]string{{"memory", "high"}}},
			{ID: "work", Columns: []string{"id", "title", "manager", "reviewer", "stage", "age_seconds", "waiting_on", "sprint"}, Rows: [][]string{
				{"#7", "Example", "demo", "peer", "handed off", "3600", "manager", "7"},
				{"demo-story", "Check changes", "demo", "peer", "submitted", "120", "reviewer", "7"},
				{"#8", "Waiting", "demo", "peer", "blocked", "45", "supervisor", "8"},
			}},
			{ID: "quota", Columns: []string{"provider", "account", "configured", "used_percent", "headroom", "status"}, Rows: [][]string{
				{"claude", "first", "true", "60", "0.4", "ok"},
				{"codex", "second", "true", "", "", "unmeasured"},
			}},
			{ID: "sessions", Columns: []string{"id", "tool", "role", "mode", "attachable", "state"}, Rows: [][]string{
				{"instance:demo", "claude", "manager", "chat", "true", "working"},
				{"weave-7-123", "codex", "worker", "weave", "true", "working"},
			}},
		},
	}
	oldHost, oldDashboard := meet.StewardHost, meet.StewardDashboard
	t.Cleanup(func() { meet.StewardHost, meet.StewardDashboard = oldHost, oldDashboard })
	meet.StewardHost = &runningSteward{}
	// Simulate a queue transition without stopping any gate-host processes.
	var transitions atomic.Int32
	meet.StewardDashboard = func(ctx context.Context) http.Handler {
		next := stewardDashboardServer(ctx).stewardHandler()
		mux := http.NewServeMux()
		mux.Handle("/", next)
		mux.HandleFunc("GET /api/sprint/stream", func(w http.ResponseWriter, r *http.Request) {
			writeStreamSnapshot(w, snapshot)
			<-r.Context().Done()
		})
		mux.HandleFunc("GET /api/sprint", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, snapshot)
		})
		for step, verb := range []string{"pause", "resume"} {
			mux.HandleFunc("POST /api/sessions/weave-7-123/"+verb, func(w http.ResponseWriter, r *http.Request) {
				if !transitions.CompareAndSwap(int32(step), int32(step+1)) {
					http.Error(w, "unexpected transition", http.StatusConflict)
					return
				}
				writeJSON(w, http.StatusOK, map[string]string{"action": verb})
			})
		}
		return mux
	}
	base, ctx, errs := domEnvWrapped(t, Options{}, func(http.Handler) http.Handler { return meet.Handler(t.Context()) })
	defer func() { assertNoJSErrors(t, "Steward", errs()) }()
	run := func(step string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, actions...); err != nil {
			var text string
			_ = chromedp.Run(ctx, chromedp.Evaluate(`document.body.innerText.slice(0,2000)`, &text))
			t.Fatalf("%s: %v\n%s", step, err, text)
		}
	}
	click := func(sel string) chromedp.Action {
		return chromedp.Tasks{
			chromedp.Evaluate(`document.querySelector('`+sel+`').scrollIntoView({block:"center"})`, nil),
			chromedp.Click(sel, chromedp.ByQuery),
		}
	}
	run("Steward dashboard", chromedp.Navigate(base+"/?app=steward"),
		chromedp.Poll(`document.querySelectorAll("bashy-stats svg[data-gauge]").length===5 &&
            document.querySelector("bashy-stats [data-gauge=fuel]").textContent==="37%" &&
            document.querySelector("bashy-stats [data-gauge=cpu]").textContent==="—" &&
            [...document.querySelectorAll("bashy-stats .instruments bashy-gauge")].every(g=>g.querySelectorAll("svg").length===1) &&
            document.querySelectorAll("bashy-gauge [data-light]").length===8 &&
            document.querySelector("bashy-gauge[data-level=warning] [data-gauge=memory]") &&
            document.querySelector("bashy-stats").innerText.includes("2 GiB free") &&
            document.querySelector("bashy-stats").innerText.includes("8 GiB free") &&
            document.querySelectorAll("bashy-stats tr[data-account]").length===2 &&
            document.querySelector("bashy-stats tr[data-account=second]").innerText.includes("unmeasured") &&
            document.querySelector("bashy-sprint details")?.dataset.sprint==="8" &&
            document.querySelector("bashy-sprint [data-light=review]:not([hidden])")?.innerText.includes("2m") &&
            document.querySelector("bashy-agents [data-session]")?.textContent.includes("manager")`, nil))
	run("gauge opens detail", click("bashy-stats [data-gauge=memory]"),
		chromedp.Poll(`document.querySelector('bashy-stats details[open] summary')?.innerText.includes("Resources")`, nil))
	run("expand sprint", click(`bashy-sprint details[data-sprint="7"] summary`),
		chromedp.Poll(`document.querySelector('bashy-sprint [data-sprint="7"] summary').innerText.includes("handed off") &&
            document.querySelector("bashy-sprint [data-story=demo-story]").getClientRects().length > 0 &&
            document.querySelector("bashy-sprint [data-story=demo-story]").innerText.includes("submitted")`, nil))
	attach := func(id, tool string) {
		t.Helper()
		run("attach "+tool, click(`bashy-agents [data-session="`+id+`"]`),
			chromedp.Poll(`document.querySelector("bashy-agents").term?.buffer.active.getLine(0)?.translateToString(true)==="`+tool+` ready"`, nil))
	}
	attach("instance:demo", "claude")
	run("steer", chromedp.Poll(`document.querySelector('[data-testid=chat-target]').innerText.includes('bashy chat steer instance:demo')`, nil),
		chromedp.SendKeys("main textarea", "next", chromedp.ByQuery),
		click(`main button[aria-label="Send message"]`),
		chromedp.Poll(`document.querySelector("bashy-agents [role=status]").innerText.includes('steer sent') || document.querySelector("bashy-agents [role=status]").innerText.includes('queued')`, nil))
	if got, err := os.ReadFile(filepath.Join(home, "claude.ctl")); err != nil || string(got) != agentpty.TextFrame("next") {
		t.Fatalf("steer frame %q, err %v", got, err)
	}
	attach("weave-7-123", "codex")
	run("pause and resume", click("bashy-agents [data-action=pause]"),
		chromedp.WaitVisible("bashy-agents [data-action=resume]", chromedp.ByQuery),
		click("bashy-agents [data-action=resume]"),
		chromedp.Poll(`document.querySelector("bashy-agents .ba-drawer").hidden`, nil))
	if transitions.Load() != 2 {
		t.Fatal("missing pause/resume")
	}
}

// The stand-in supervisor reacts only to a request received through the
// private DM transport. The browser observes the actual board stream.
func TestDOMStewardChatHandoff(t *testing.T) {
	sandbox := newStewardSandbox(t)
	t.Setenv("USER", "owner")
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	host, dashboard := meet.StewardHost, meet.StewardDashboard
	roles, steer := bus.HostRoles, bus.SteerFrame
	t.Cleanup(func() {
		meet.StewardHost, meet.StewardDashboard = host, dashboard
		bus.HostRoles, bus.SteerFrame = roles, steer
	})
	meet.StewardHost = &runningSteward{}
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "steward", Topic: "steward.host", Holder: "planner"}}
	}
	request := make(chan string, 1)
	bus.SteerFrame = func(sock, text string) error {
		if sock == filepath.Join(sandbox.home, "planner.sock") {
			select {
			case request <- text:
			default:
			}
		}
		return nil
	}
	s := stewardDashboardServer(t.Context())
	refresh := func() {
		work := sandbox.work(t)
		seat := board.PanelView{ID: "steward", Columns: []string{"holder", "agent", "tool", "model"}, Rows: [][]string{{"planner", "planner", "claude", "opus5"}}}
		s.boards.mu.Lock()
		s.boards.board = &board.Board{GeneratedAt: time.Now(), Panels: []board.PanelView{seat, work}}
		s.boards.at = time.Now()
		s.boards.mu.Unlock()
	}
	refresh()
	meet.StewardDashboard = func(context.Context) http.Handler { return s.stewardHandler() }
	base, ctx, errs := domEnvWrapped(t, Options{}, func(http.Handler) http.Handler {
		return meet.Handler(t.Context())
	})
	defer func() { assertNoJSErrors(t, "Steward chat", errs()) }()
	fail := func(err error) {
		t.Helper()
		var body string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`document.body.innerText.slice(-1800)`, &body))
		t.Fatalf("chat: %v\n%s", err, body)
	}
	const prompt = "Run backlog sprint #1 and hand it to builder with yourself as reviewer."
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/?app=steward"),
		chromedp.Poll(`document.querySelector('[data-testid=chat-target]')?.innerText.includes("planner · claude · opus5") &&
			document.querySelector('main textarea:not(:disabled)') != null`, nil),
		chromedp.SendKeys("main textarea", prompt, chromedp.ByQuery),
		chromedp.Click(`main button[aria-label="Send message"]`, chromedp.ByQuery)); err != nil {
		fail(err)
	}
	select {
	case text := <-request:
		if !strings.HasSuffix(text, prompt) {
			t.Fatalf("unexpected supervisor request %q", text)
		}
		t.Log("private Steward request delivered to planner")
	case <-time.After(8 * time.Second):
		fail(context.DeadlineExceeded)
	}
	sandbox.handoff(t)
	refresh()
	if err := chromedp.Run(ctx, chromedp.Poll(`(() => {
		const text = document.querySelector('bashy-sprint [data-sprint="1"] summary')?.innerText || "";
		return ["handed off","manager builder","reviewer planner"].every(part => text.includes(part));
	})()`, nil)); err != nil {
		fail(err)
	}
	t.Log("live Steward route shows handed off, manager builder, reviewer planner")
}

// Keep serving the already-loaded shell while the Meet API is unavailable.
func TestDOMStewardMeetDown(t *testing.T) {
	base, ctx, errs := domEnvWrapped(t, Options{}, func(http.Handler) http.Handler {
		h := meet.Handler(t.Context())
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/observe") {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Meet unavailable"})
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	defer func() { assertNoJSErrors(t, "offline", errs()) }()
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/?app=steward"),
		chromedp.Poll(`document.querySelector('main textarea') != null && document.querySelector('[data-testid=chat-target]')?.innerText.includes('bashy meet serve')`, nil)); err != nil {
		t.Fatal(err)
	}
}

// No recording device or model required. The recorder produces a known clip
// for a registered local command and the person never presses Send.
func TestDOMStewardVoiceDraft(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv("VOICE_TEST_PROVIDER", "1")
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := fleet.New().SaveCommand(fleet.Command{Name: "voice-oss", Provides: []string{"transcribe"}, Route: "oss", Effects: []string{"read", "write"}, Exec: []string{exe, "-test.run=^TestVoiceProviderHelper$"}}); err != nil {
		t.Fatal(err)
	}
	old := meet.StewardHost
	meet.StewardHost = &runningSteward{}
	t.Cleanup(func() { meet.StewardHost = old })
	var sends atomic.Int32
	base, ctx, errs := domEnvWrapped(t, Options{}, func(http.Handler) http.Handler {
		h := meet.Handler(t.Context())
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/dms/steward/messages":
				sends.Add(1)
				http.Error(w, "unexpected send", 400)
			case "/api/sprint/stream":
				writeStreamSnapshot(w, map[string]any{})
				<-r.Context().Done()
			case "/api/steward/trip":
				writeJSON(w, 200, map[string]any{})
			default:
				h.ServeHTTP(w, r)
			}
		})
	})
	defer func() { assertNoJSErrors(t, "speech draft", errs()) }()
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/?app=steward"),
		chromedp.Evaluate(`(() => {
			navigator.mediaDevices.getUserMedia = async () => ({getTracks:()=>[]});
			window.MediaRecorder = class {
				constructor(stream){this.stream=stream;this.mimeType="audio/webm"}
				start(){this.state="recording"}
				stop(){this.state="inactive";this.ondataavailable({data:new Blob(["clip"])});this.onstop()}
			};
		})()`, nil),
		chromedp.Poll(`!!document.querySelector('[data-testid=voice-button]:enabled')`, nil),
		chromedp.Click("[data-testid=voice-button]", chromedp.ByQuery),
		chromedp.Click(`[aria-label="Stop recording"]`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector("main textarea").value==="review me"`, nil)); err != nil {
		var body string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`document.body.innerText.slice(-800)`, &body))
		t.Fatalf("voice: %v %s", err, body)
	}
	if sends.Load() != 0 {
		t.Fatal("dictation sent a message without review")
	}
}

// The dashboard source and the POST both use the isolated approval store.
// Keep the SSE feed, evaluator and decision handler in the loop.
func TestDOMStewardDecisions(t *testing.T) {
	base, ctx, errs := stewardNeedsWindow(t)
	req := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Which track?",
		Options: []ask.ApprovalOption{{ID: "first", Name: "First"}, {ID: "second", Name: "Second"}, {ID: "third", Name: "Third"}}, Recommend: "second"})
	defer func() { assertNoJSErrors(t, "Steward decisions", errs()) }()
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/?app=steward"),
		chromedp.Poll(`document.querySelector('[data-gauge="decisions"]')?.textContent==="1"`, nil, chromedp.WithPollingTimeout(12*time.Second)),
		chromedp.Click(`[data-gauge="decisions"]`, chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector(".bd-need .acts button") &&
			document.querySelector(".bd-need")?.textContent.includes("Recommended: second Second") &&
			document.querySelector(".bd-need code")?.textContent.includes("bashy approve allow") &&
			document.querySelector(".need-host a[href$='/login']") != null`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Click(`.need-host a[href$='/login']`, chromedp.ByQuery),
		chromedp.SendKeys(`input[name=password]`, "test-password", chromedp.ByQuery),
		chromedp.Click(`button[type=submit]`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-gauge="decisions"]`, chromedp.ByQuery),
		chromedp.Click(`[data-gauge="decisions"]`, chromedp.ByQuery),
		chromedp.Poll(`[...document.querySelectorAll(".bd-need .acts button")].map(b=>b.textContent).join("|")==="Recommended: second Second|first First|third Third|Decline all"`, nil),
		chromedp.Click(".bd-need button.rec", chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector(".bd-need") && document.querySelector('[data-gauge="decisions"]')?.textContent==="0"`, nil, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		var text string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector("bashy-stats")?.innerText || ""`, &text))
		t.Fatalf("decisions: %v, instruments %q", err, text)
	}
	if d, ok := ask.LoadDecision(req.ID); !ok || d.Verdict != ask.VerdictAllow || d.OptionID != "second" || d.Via != ask.ViaBoard {
		t.Fatalf("saved decision = %+v, found %v", d, ok)
	}
}

// stewardNeedsWindow serves the Steward window over its own approval store,
// with the dashboard source, the SSE feed, the evaluator and the decision
// handler in the loop, and its owner signing in with the test password.
func stewardNeedsWindow(t *testing.T) (base string, ctx context.Context, errs func() []string) {
	t.Helper()
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_STEWARD_DIR", t.TempDir())
	t.Setenv("BASHY_OTEL_QUERY_URL", "http://127.0.0.1:1")
	isolateNeedsStore(t)
	previous, host := collectBoardFn, meet.StewardHost
	t.Cleanup(func() { collectBoardFn, meet.StewardHost = previous, host })
	meet.StewardHost = &runningSteward{}
	collectBoardFn = func(ctx context.Context) (*board.Board, error) {
		for _, source := range board.DefaultSources() {
			if source.Name() == "dashboard" {
				return collectBoardFrom(ctx, []board.Source{source})
			}
		}
		return nil, fmt.Errorf("missing dashboard source")
	}
	dashboard := meet.StewardDashboard
	t.Cleanup(func() { meet.StewardDashboard = dashboard })
	meet.StewardDashboard = func(ctx context.Context) http.Handler {
		s := stewardDashboardServer(ctx)
		s.auth = hostauth.StubAuth{Want: map[string]string{currentOSUser(): "test-password"}}
		return s.stewardHandler()
	}
	base, ctx, errs = domEnvWrapped(t, Options{}, func(http.Handler) http.Handler { return meet.Handler(t.Context()) })
	return base, ctx, errs
}

// In the Steward window too a report is never drawn as a decision: the reports
// stand apart, folded with their count, and the badge counts the one decision,
// not the five reports. The signed-in owner clears them with one button
// through the real route, without opening the fold. Five reports leave; the
// decision stays, with its buttons, and the badge still reads one.
func TestDOMStewardReportsClear(t *testing.T) {
	base, ctx, errs := stewardNeedsWindow(t)
	var reports []string
	for _, title := range []string{"Report one", "Report two", "Report three", "Report four", "Report five"} {
		reports = append(reports, raiseNeed(t, ask.NeedSpec{Kind: ask.NeedTriage, Title: title}).ID)
	}
	decision := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Which track?",
		Options: []ask.ApprovalOption{{ID: "first", Name: "First"}, {ID: "second", Name: "Second"}}, Recommend: "second"}).ID
	defer func() { assertNoJSErrors(t, "Steward reports", errs()) }()
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/?app=steward"),
		chromedp.Poll(`document.querySelector('[data-gauge="decisions"]')?.textContent==="1"`, nil, chromedp.WithPollingTimeout(12*time.Second)),
		chromedp.Click(`[data-gauge="decisions"]`, chromedp.ByQuery),
		// Signed out, the decision offers the sign-in and the reports offer nothing.
		chromedp.Poll(`document.querySelectorAll('.bd-reports .bd-need.report').length === 5 && !document.querySelector('.bd-reports button') &&
			document.querySelector('.bd-reports details').open === false && document.querySelector('.bd-reports summary').textContent.startsWith('Reports (5)')`,
			nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Click(`.need-host a[href$='/login']`, chromedp.ByQuery),
		chromedp.SendKeys(`input[name=password]`, "test-password", chromedp.ByQuery),
		chromedp.Click(`button[type=submit]`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-gauge="decisions"]`, chromedp.ByQuery),
		chromedp.Click(`[data-gauge="decisions"]`, chromedp.ByQuery),
		// The clear is there while the reports are folded: no opening needed.
		chromedp.Poll(`(() => {
			const b = document.querySelector('.bd-reports .acts button');
			if (!b || document.querySelectorAll('.bd-reports button').length !== 1) return false;
			const r = b.getBoundingClientRect();
			return r.width > 0 && r.height > 0 && document.querySelector('.bd-reports details').open === false;
		})()`, nil),
		chromedp.Click(`.bd-reports .acts button`, chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector('.bd-reports') && document.querySelectorAll('.bd-need').length === 1 &&
			document.querySelectorAll('.bd-need .acts button').length === 3 && document.querySelector('[data-gauge="decisions"]')?.textContent==="1"`,
			nil, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		var text string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector("bashy-stats")?.innerText || ""`, &text))
		t.Fatalf("reports: %v, instruments %q", err, text)
	}
	for _, id := range reports {
		if d, ok := ask.LoadDecision(id); !ok || d.Via != ask.ViaBoard || d.Verdict != ask.VerdictAllow || d.OptionID != "" {
			t.Fatalf("report %s: decided=%v decision=%+v", id, ok, d)
		}
	}
	if _, decided := ask.LoadDecision(decision); decided {
		t.Fatal("the clear-all answered the decision")
	}
}
