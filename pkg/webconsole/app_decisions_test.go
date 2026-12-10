// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
)

// fakeDecisionApp is an app server with one pending decision. It records the
// facet each call came with and the option posted back.
type fakeDecisionApp struct {
	mu      sync.Mutex
	facets  []string
	answers map[string]string
	at      string
}

func (f *fakeDecisionApp) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /decisions.json", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.facets = append(f.facets, r.Header.Get(FacetHeader))
		done := f.answers["b1"] != ""
		f.mu.Unlock()
		doc := appDecisions{Schema: DecisionsSchema}
		if !done {
			doc.Decisions = []appDecision{{ID: "b1", Title: "Ana books the intro call. Confirm it?",
				Options:   []appDecisionOption{{ID: "confirm", Label: "Confirm"}, {ID: "decline", Label: "Decline"}},
				Recommend: "confirm", At: f.at, Fields: []string{"total_cents=0:cents"}}}
		}
		_ = json.NewEncoder(w).Encode(doc)
	})
	mux.HandleFunc("POST /decisions/{id}", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Option string }
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get(FacetHeader) != FacetOwner {
			http.Error(w, "owner only", http.StatusForbidden)
			return
		}
		if f.answers == nil {
			f.answers = map[string]string{}
		}
		f.answers[r.PathValue("id")] = body.Option
	})
	return mux
}

func (f *fakeDecisionApp) answer(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.answers[id]
}

func runningProc(t *testing.T, h http.Handler) *serverProc {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &serverProc{addr: strings.TrimPrefix(srv.URL, "http://"), exited: make(chan struct{})}
}

func waitDecisionPosted(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// A visitor's booking leaves a decision in the app; the console raises it to
// the owner's chain once, as the owner, and posts the owner's answer back.
func TestAppDecisionRaisedToOwnerAndAnswered(t *testing.T) {
	isolateNeedsStore(t)
	t.Setenv("BASHY_AGENT", "")
	app := &fakeDecisionApp{}
	p := runningProc(t, app.handler())
	s := &shapedServers{}
	a := &shapedApp{name: "professional", owner: currentOSUser()}

	s.syncDecisions(a, p)
	s.syncDecisions(a, p) // a second write while undecided raises nothing new
	reqs, err := ask.List()
	if err != nil {
		t.Fatal(err)
	}
	var id string
	for _, r := range reqs {
		if r.Approval != nil && r.Approval.Need != nil && r.Approval.Need.Key == decisionKey("professional", "b1") {
			if id != "" {
				t.Fatal("the decision was raised twice")
			}
			id = r.ID
			if r.Approval.Need.App != "professional" || r.Approval.Need.Recommend != "confirm" {
				t.Fatalf("raised need = %+v", r.Approval.Need)
			}
		}
	}
	if id == "" {
		t.Fatalf("no request raised for the decision; have %d requests", len(reqs))
	}
	if got := app.facets; len(got) == 0 || got[0] != FacetOwner {
		t.Fatalf("decisions read with facets %v, want owner", got)
	}
	if _, err := ask.Decide(id, ask.Decision{Verdict: ask.VerdictAllow, OptionID: "decline", By: currentOSUser()},
		ask.DecideOpts{Via: ask.ViaBoard, Caller: ask.Caller{Human: currentOSUser()}}); err != nil {
		t.Fatal(err)
	}
	waitDecisionPosted(t, "the answer posted to the app", func() bool { return app.answer("b1") == "decline" })
}

// An answer that arrives after the app's server stopped is posted the next
// time the app runs.
func TestAppDecisionAnswerWaitsForTheNextRun(t *testing.T) {
	isolateNeedsStore(t)
	t.Setenv("BASHY_AGENT", "")
	app := &fakeDecisionApp{}
	stopped := &serverProc{addr: "127.0.0.1:1", exited: make(chan struct{})}
	close(stopped.exited)
	s := &shapedServers{}
	a := &shapedApp{name: "professional", owner: currentOSUser()}
	s.decisions.defer_(decisionKey("professional", "b1"), "confirm")
	if s.postDecision(a, stopped, "b1", "confirm") {
		t.Fatal("posted to a stopped server")
	}
	s.flushDecisions(a, runningProc(t, app.handler()))
	if got := app.answer("b1"); got != "confirm" {
		t.Fatalf("answer after restart = %q, want confirm", got)
	}
}

// An app without the contract (404) is skipped quietly.
func TestAppDecisionNoContract(t *testing.T) {
	isolateNeedsStore(t)
	p := runningProc(t, http.NotFoundHandler())
	s := &shapedServers{}
	s.syncDecisions(&shapedApp{name: "notes", owner: currentOSUser()}, p)
	reqs, _ := ask.List()
	if len(reqs) != 0 {
		t.Fatalf("raised %d requests for an app without decisions", len(reqs))
	}
}

// Reads re-sync an app's decisions at most once a minute.
func TestAppDecisionResyncThrottle(t *testing.T) {
	var b decisionBridge
	now := time.Now()
	if !b.due("professional", now) || b.due("professional", now.Add(30*time.Second)) || !b.due("professional", now.Add(61*time.Second)) || !b.due("club", now) {
		t.Fatal("resync throttle is wrong")
	}
}
