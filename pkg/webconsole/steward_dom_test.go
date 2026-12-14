//go:build verifydom && meetspa

package webconsole

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/board"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
)

type runningSteward struct{ dashboardSteward }

func (*runningSteward) Status(context.Context) (meet.StewardStatus, error) {
	return meet.StewardStatus{Running: true, Seat: "live", Agent: "demo",
		Agents: []meet.StewardAgentOption{{Name: "demo", Tool: "claude", Band: 3, Current: true}}}, nil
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
	snapshot := map[string]any{
		"resources": map[string]any{
			"memory": map[string]int{"used_percent": 75, "available_bytes": 2 << 30},
			"disks":  []map[string]int{{"used_percent": 50, "free_bytes": 8 << 30}},
		},
		"panels": []board.PanelView{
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
	click := func(sel string) chromedp.Action { return chromedp.Click(sel, chromedp.ByQuery) }
	run("Steward dashboard", chromedp.Navigate(base+"/?app=steward"),
		chromedp.Poll(`document.querySelectorAll("bashy-stats svg[data-gauge]").length===5 &&
            document.querySelector("bashy-stats [data-gauge=fuel]").textContent==="40%" &&
            document.querySelector("bashy-stats").innerText.includes("2 GiB free") &&
            document.querySelector("bashy-stats").innerText.includes("8 GiB free") &&
            document.querySelectorAll("bashy-stats tr[data-account]").length===2 &&
            document.querySelector("bashy-stats tr[data-account=second]").innerText.includes("unmeasured") &&
            document.querySelector("bashy-sprint details")?.dataset.sprint==="8" &&
            document.querySelector("bashy-sprint [data-light=review]:not([hidden])")?.innerText.includes("2m") &&
            document.querySelector("bashy-agents [data-session]")?.textContent.includes("manager")`, nil))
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
	run("steer", chromedp.SendKeys("bashy-agents .ba-steer input", "next", chromedp.ByQuery),
		click("bashy-agents [data-action=steer]"),
		chromedp.Poll(`document.querySelector("bashy-agents .ba-steer input").value === ""`, nil))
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
