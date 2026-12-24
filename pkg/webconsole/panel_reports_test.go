// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/websession"
)

func boardWithNeeds(t *testing.T) http.Handler {
	t.Helper()
	h, s := newBoardTestServer(t)
	s.boards.mu.Lock()
	s.boards.board, s.boards.at = fakeBoard(t), time.Now()
	s.boards.mu.Unlock()
	return h
}

// needsByTitle reads the board as the given viewer (nil: an unsigned one on
// loopback) and returns its needs list by title.
func needsByTitle(t *testing.T, h http.Handler, cookie *http.Cookie) map[string]map[string]any {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/sprint", nil)
	r.RemoteAddr = "127.0.0.1:5555"
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("overview = %d (%s)", w.Code, w.Body.String())
	}
	var d map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatalf("overview: %v (%s)", err, w.Body.String())
	}
	out := map[string]map[string]any{}
	ns, _ := d["needs_you"].([]any)
	for _, x := range ns {
		n, _ := x.(map[string]any)
		out[n["title"].(string)] = n
	}
	return out
}

// A report that needs no decision is marked as one on the board: a triage
// request, or the info notice the automatic intake raises (it carries a tier).
// An info request an agent raises to ask something is a question, not a
// report. Nor is a tagged report, an approval or a decision: a clear-all must
// never answer them. A request also carries what `bashy approve show` names
// and the card lacked: the default, the precedent behind the recommendation,
// the declared fields and effects.
func TestBoardOverviewMarksReportsAndCarriesTheDefault(t *testing.T) {
	isolateNeedsStore(t)
	raiseNeed(t, ask.NeedSpec{Kind: ask.NeedTriage, Title: "bashy git: unknown flag", Refs: []string{"todo:fb-1"}})
	raiseNeed(t, ask.NeedSpec{Kind: ask.NeedInfo, Title: "Session server incident", Tier: "p0", Urgency: "urgent"})
	raiseNeed(t, ask.NeedSpec{Kind: ask.NeedInfo, Title: "Which database shall I use for the import?"})
	raiseNeed(t, ask.NeedSpec{Kind: ask.NeedTriage, Title: "Report six", Risk: []string{"money"}})
	raiseNeed(t, ask.NeedSpec{Kind: ask.NeedApproval, Title: "Deploy the hotfix"})
	raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Drive Duet through your browser?",
		Options:   []ask.ApprovalOption{{ID: "drive", Name: "Drive Duet anyway"}, {ID: "sheet", Name: "I type them myself"}},
		Recommend: "sheet", Default: "sheet", Fields: []ask.FieldValue{{Name: "cost", Value: 5, Unit: "usd"}}})

	byTitle := needsByTitle(t, boardWithNeeds(t), nil)
	if len(byTitle) != 6 {
		t.Fatalf("needs_you holds %d: %v", len(byTitle), byTitle)
	}
	for title, report := range map[string]bool{
		"bashy git: unknown flag": true, "Session server incident": true,
		"Which database shall I use for the import?": false, "Report six": false,
		"Deploy the hotfix": false, "Drive Duet through your browser?": false,
	} {
		if got := byTitle[title]["report"] == true; got != report {
			t.Errorf("%q: marked as a report = %v, want %v", title, got, report)
		}
	}
	card := byTitle["Drive Duet through your browser?"]
	if card["default"] != "sheet" || card["recommend"] != "sheet" {
		t.Errorf("default/recommend: %v / %v", card["default"], card["recommend"])
	}
	if fields, _ := card["fields"].([]any); len(fields) != 1 || !strings.Contains(fields[0].(map[string]any)["name"].(string), "cost") {
		t.Errorf("declared fields: %v", card["fields"])
	}
}

// The board's clear-all answers the signed-in owner's reports and nothing
// else: with one real approval among five reports, the approval stays open.
func TestBoardClearReportsSignedInOwner(t *testing.T) {
	isolateNeedsStore(t)
	t.Setenv("BASHY_HOME", t.TempDir())
	sessions := websession.NewStore(time.Hour, []byte("test-key-test-key-test-key-32byt"))
	_, h, closer, err := newHandler(Options{Ctx: context.Background(), RequireLogin: true, Sessions: sessions})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer() })
	val, err := sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: sessionCookie, Value: val}

	var reports []string
	for _, title := range []string{"Report one", "Report two", "Report three", "Report four", "Report five"} {
		reports = append(reports, raiseNeed(t, ask.NeedSpec{Kind: ask.NeedTriage, Title: title}).ID)
	}
	approval := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedApproval, Title: "Deploy the hotfix"}).ID

	clear := func(cookie *http.Cookie) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/sprint/needs/reports/clear", nil)
		r.RemoteAddr = "127.0.0.1:5555"
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	if code, body := clear(nil); code != http.StatusForbidden {
		t.Fatalf("unsigned clear = %d (%v), want 403", code, body)
	}
	for _, id := range reports {
		if _, decided := ask.LoadDecision(id); decided {
			t.Fatalf("an unsigned caller cleared %s", id)
		}
	}
	if code, body := clear(cookie); code != http.StatusOK || body["cleared"] != float64(len(reports)) {
		t.Fatalf("signed-in clear = %d %v", code, body)
	}
	if _, decided := ask.LoadDecision(approval); decided {
		t.Fatal("the clear-all answered the approval")
	}
	if left := needsByTitle(t, h, cookie); len(left) != 1 || left["Deploy the hotfix"] == nil {
		t.Fatalf("after the clear: %v", left)
	}
	if code, body := clear(cookie); code != http.StatusOK || body["cleared"] != float64(0) {
		t.Fatalf("a second clear = %d %v", code, body)
	}
}
