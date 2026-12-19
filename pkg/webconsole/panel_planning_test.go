// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/websession"
	"golang.org/x/net/html"
)

// isolatePlanning points every store the agenda reads (todo lists, sprint
// board, request store, shape proposals) at scratch dirs and runs inside a
// scratch repository, so the summary counts only what the test raised.
func isolatePlanning(t *testing.T) {
	t.Helper()
	isolateNeedsStore(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	repo := filepath.Join(root, "repo")
	for _, d := range []string{home, filepath.Join(repo, ".git")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_TODO_DIR", filepath.Join(home, "todo"))
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Chdir(repo)
}

// A-40: the overview carries the one box's summary from the agenda record.
func TestBoardOverviewCarriesNeedsSummary(t *testing.T) {
	t.Run("three waiting", func(t *testing.T) {
		isolatePlanning(t)
		raiseNeed(t, ask.NeedSpec{Kind: ask.NeedInfo, Title: "FYI the nightly ran long"})
		raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Pick the release name",
			Options: []ask.ApprovalOption{{ID: "a"}, {ID: "b"}}})
		raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Production is down: roll back?", Urgency: "urgent",
			Options: []ask.ApprovalOption{{ID: "roll"}, {ID: "hold"}}})
		h, s := newBoardTestServer(t)
		s.boards.mu.Lock()
		s.boards.board, s.boards.at = fakeBoard(t), time.Now()
		s.boards.mu.Unlock()

		d := getJSON(t, h, "/api/sprint")
		n, _ := d["needs"].(map[string]any)
		if n == nil {
			t.Fatalf("overview has no needs summary: warnings=%v", d["warnings"])
		}
		if n["count"] != float64(3) || n["severity"] != "red" ||
			!strings.HasPrefix(n["line"].(string), "Production is down: roll back?") {
			t.Fatalf("needs = %v, want count 3, severity red and the red item's line", n)
		}
		by, _ := n["by_severity"].(map[string]any)
		if by["red"] != float64(1) || by["amber"] != float64(1) || by["grey"] != float64(1) {
			t.Fatalf("by_severity = %v, want one of each", by)
		}
		if _, ok := n["items"]; ok {
			t.Fatal("the overview carries the summary only; the list is the planning panel's")
		}
		if ns, _ := d["needs_you"].([]any); len(ns) != 3 {
			t.Fatalf("needs_you = %d rows, want 3 for the panel", len(ns))
		}
		if n["approvals"] != float64(3) {
			t.Fatalf("approvals = %v, want 3", n["approvals"])
		}
		if na, _ := n["newest_approval"].(map[string]any); na == nil || na["title"] != "Production is down: roll back?" || na["id"] == "" {
			t.Fatalf("newest_approval = %v, want the newest request's id and title", n["newest_approval"])
		}
	})
	t.Run("none waiting", func(t *testing.T) {
		isolatePlanning(t)
		h, s := newBoardTestServer(t)
		s.boards.mu.Lock()
		s.boards.board, s.boards.at = fakeBoard(t), time.Now()
		s.boards.mu.Unlock()
		n, _ := getJSON(t, h, "/api/sprint")["needs"].(map[string]any)
		if n == nil || n["count"] != float64(0) || n["severity"] != "none" || n["approvals"] != float64(0) || n["newest_approval"] != nil {
			t.Fatalf("needs = %v, want count 0 and severity none", n)
		}
	})
}

// A-41: the page has one Needs-you box, and the list lives in the planning panel.
func TestBoardPageHasOneNeedsBoxAndPlanningPanel(t *testing.T) {
	h, _ := newBoardTestServer(t)
	page := do(h, "GET", "/sprint/", "127.0.0.1:5555", nil)
	if page.Code != http.StatusOK {
		t.Fatalf("board page = %d", page.Code)
	}
	doc, err := html.Parse(strings.NewReader(page.Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	var boxes int
	var mainEl, list, plan *html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if n.Data == "bashy-needs" {
				boxes++
			}
			for _, a := range n.Attr {
				if a.Key == "id" && a.Val == "bd-page" {
					mainEl = n
				}
				if a.Key == "id" && a.Val == "bd-needs" {
					list = n
				}
				if a.Key == "id" && a.Val == "bd-plan" {
					plan = n
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if boxes != 1 {
		t.Fatalf("page has %d bashy-needs boxes, want exactly one", boxes)
	}
	if plan == nil || list == nil || mainEl == nil {
		t.Fatalf("page lacks main (%v), planning panel (%v) or needs list (%v)", mainEl != nil, plan != nil, list != nil)
	}
	var topElems []string
	for c := mainEl.FirstChild; c != nil && len(topElems) < 3; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		label := c.Data
		for _, a := range c.Attr {
			if a.Key == "id" && a.Val != "" {
				label += "#" + a.Val
			}
		}
		topElems = append(topElems, label)
	}
	if got := strings.Join(topElems, ","); got != "bashy-needs#bd-needs-box,section#bd-plan,bashy-stats" {
		t.Fatalf("top of #bd-page = %q, want bashy-needs#bd-needs-box,section#bd-plan,bashy-stats", got)
	}
	inside := false
	for p := list.Parent; p != nil; p = p.Parent {
		if p == plan {
			inside = true
		}
	}
	if !inside {
		t.Fatal("the needs list must sit inside the planning panel, not on the overview")
	}
	for _, a := range plan.Attr {
		if a.Key == "hidden" {
			goto closed
		}
	}
	t.Fatal("the planning panel must be closed until the person asks to plan")
closed:

	stats := do(h, "GET", "/stats.js", "127.0.0.1:5555", nil).Body.String()
	for _, want := range []string{"customElements.define('bashy-needs'", "Plan with me", "bashy-plan", "textContent",
		"n.approvals", "n.newest_approval", "open requests · latest:", "No open requests waiting on you."} {
		if !strings.Contains(stats, want) {
			t.Errorf("stats.js lacks %q", want)
		}
	}
	// The box draws the agenda record only (Sprint 938): it computes no count
	// or newest request of its own from needs_you.
	if idx := strings.Index(stats, "// bashy-needs:"); idx >= 0 && strings.Contains(stats[idx:], "needs_you") {
		t.Error("bashy-needs computes from needs_you; draw the record's approvals and newest_approval")
	}
	if idx := strings.Index(stats, "// bashy-needs:"); idx < 0 {
		t.Error("stats.js lacks the bashy-needs section")
	} else if strings.Contains(stats[idx:], "innerHTML") {
		t.Error("bashy-needs draws record strings as markup; use textContent")
	}
	js := do(h, "GET", "/board.js", "127.0.0.1:5555", nil).Body.String()
	if strings.Contains(js, `$("bd-needs-box").requests`) {
		t.Error("board.js feeds the box needs_you; the box draws the agenda record only")
	}
	for _, want := range []string{`$("bd-needs-box").needs`, `"bashy-plan", openPlan`, `api/sprint/agenda`,
		`meetHref("dm", agent)`, "bashy steward start", "plan my sprints with me", `ch.kind === "needs"`} {
		if !strings.Contains(js, want) {
			t.Errorf("board.js lacks %q", want)
		}
	}
	if i, j := strings.Index(js, "// ---- planning panel"), strings.Index(js, "function init()"); i < 0 || j < i {
		t.Error("board.js lacks the planning panel section")
	} else if strings.Contains(js[i:j], "innerHTML") {
		t.Error("the planning panel draws record strings as markup; use textContent")
	}
}

// A-42: a message in the planning conversation decides nothing; the signed-in
// owner's answer does, once.
func TestBoardPlanningMessageDecidesNothing(t *testing.T) {
	isolatePlanning(t)
	sessions := websession.NewStore(time.Hour, []byte("test-key-test-key-test-key-32byt"))
	s, h, closer, err := newHandler(Options{Ctx: context.Background(), RequireLogin: true, Sessions: sessions})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer() })
	s.boards.mu.Lock()
	s.boards.board, s.boards.at = fakeBoard(t), time.Now()
	s.boards.mu.Unlock()
	val, err := sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: sessionCookie, Value: val}

	r := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Merge sprint 917?",
		Options: []ask.ApprovalOption{{ID: "merge"}, {ID: "wait"}}, Recommend: "merge"})

	// The planning conversation is the Meet 1:1 with the steward seat's agent;
	// this records the same event its composer writes, worded as an answer.
	t.Setenv("HOME", t.TempDir()) // the agent catalog: one scratch seat
	if err := fleet.New().SaveAgent(fleet.Agent{Name: "planner", Tool: "claude"}); err != nil {
		t.Fatal(err)
	}
	if _, err := meet.DirectMessage("planner", currentOSUser(),
		"bashy approve allow "+r.ID+" --option merge — yes, merge it"); err != nil {
		t.Fatalf("send the planning message: %v", err)
	}
	if _, ok := ask.LoadDecision(r.ID); ok {
		t.Fatal("a planning message decided the request")
	}
	if ns, _ := getJSONWith(t, h, "/api/sprint", cookie)["needs_you"].([]any); len(ns) != 1 {
		t.Fatalf("after the message needs_you = %v, want the request still pending", ns)
	}

	// The planning panel's record is the owner's.
	if w := doWith(h, "/api/sprint/agenda", nil); w.Code != http.StatusForbidden {
		t.Fatalf("agenda without a sign-in = %d, want 403", w.Code)
	}
	if w := doWith(h, "/api/sprint/agenda", cookie); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `"backlog"`) || !strings.Contains(w.Body.String(), "Merge sprint 917?") {
		t.Fatalf("agenda for the owner = %d %s", w.Code, w.Body.String())
	}

	if w := postAnswer(h, r.ID, `{"verdict":"allow","option":"merge"}`, cookie); w.Code != http.StatusOK {
		t.Fatalf("owner answer = %d (%s)", w.Code, w.Body.String())
	}
	if d, ok := ask.LoadDecision(r.ID); !ok || d.OptionID != "merge" {
		t.Fatalf("decision = %+v, %v", d, ok)
	}
	if w := postAnswer(h, r.ID, `{"verdict":"deny"}`, cookie); w.Code != http.StatusConflict {
		t.Fatalf("second answer = %d, want 409", w.Code)
	}
	n, _ := getJSONWith(t, h, "/api/sprint", cookie)["needs"].(map[string]any)
	if n == nil || n["count"] != float64(0) {
		t.Fatalf("after the answer needs = %v, want count 0 at once", n)
	}
}

// doWith GETs path from loopback, with a session cookie when one is given.
func doWith(h http.Handler, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.RemoteAddr = "127.0.0.1:5555"
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func getJSONWith(t *testing.T, h http.Handler, path string, cookie *http.Cookie) map[string]any {
	t.Helper()
	w := doWith(h, path, cookie)
	var out map[string]any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("GET %s = %d (%s)", path, w.Code, w.Body.String())
	}
	return out
}
