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

// A report needs no decision, so it is left out of the board's needs_you: a
// triage request and the info notice the automatic intake raises (it carries a
// tier) are both silent and do not appear (todo 8b2f9be8755f). What stays is
// what a person must decide — an info question an agent asks, a risk-tagged
// report, an approval and a decision — and each carries what `bashy approve
// show` names and the card lacked: the default, the precedent behind the
// recommendation, the declared fields and effects.
func TestBoardOverviewLeavesOutReportsAndCarriesTheDefault(t *testing.T) {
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
	// The two reports are silent; the four a person must decide remain.
	if len(byTitle) != 4 {
		t.Fatalf("needs_you holds %d: %v", len(byTitle), byTitle)
	}
	for _, silent := range []string{"bashy git: unknown flag", "Session server incident"} {
		if _, ok := byTitle[silent]; ok {
			t.Errorf("a report reached the board: %q", silent)
		}
	}
	for _, title := range []string{
		"Which database shall I use for the import?", "Report six",
		"Deploy the hotfix", "Drive Duet through your browser?",
	} {
		if byTitle[title] == nil {
			t.Errorf("%q is missing from needs_you", title)
			continue
		}
		if byTitle[title]["report"] == true {
			t.Errorf("%q is marked as a report", title)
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

// Reports are silent now, so there is nothing for the board's clear-all to
// answer: it still guards on a signed-in owner, never touches the real
// approval, and clears zero (todo 8b2f9be8755f; the button and ask.ClearReports
// are left in place but inert, to be retired separately).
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
	if code, body := clear(cookie); code != http.StatusOK || body["cleared"] != float64(0) {
		t.Fatalf("signed-in clear = %d %v; reports are silent, nothing to clear", code, body)
	}
	for _, id := range reports {
		if _, decided := ask.LoadDecision(id); decided {
			t.Fatalf("the clear-all answered a silent report %s", id)
		}
	}
	if _, decided := ask.LoadDecision(approval); decided {
		t.Fatal("the clear-all answered the approval")
	}
	// The reports were never in the person's queue; only the approval waits.
	if left := needsByTitle(t, h, cookie); len(left) != 1 || left["Deploy the hotfix"] == nil {
		t.Fatalf("after the clear: %v", left)
	}
}
