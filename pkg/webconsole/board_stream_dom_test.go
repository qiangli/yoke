//go:build verifydom

package webconsole

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/ask"
)

func newRecorder(next http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	next.ServeHTTP(rec, req)
	return rec
}

func clonePath(req *http.Request, path string) *http.Request {
	r2 := req.Clone(req.Context())
	r2.URL.Path = path
	return r2
}

// The streamed board (Story #3527): the shell paints first, a snapshot
// and then keyed differences arrive over one SSE stream, and a
// difference patches only the node it names. These are browser tests
// because every failure mode lives in the DOM — a sibling node replaced,
// a focused input cleared — and none of it is visible to a byte test.
//
// Run: go test ./pkg/webconsole -tags verifydom -run Stream

// A difference for one story patches its sprint card only: the sibling
// card keeps its exact DOM node, and a focused filter input keeps both
// focus and text.
func TestDOMStreamDiffPatchesOneCardOnly(t *testing.T) {
	stubFilterBoard(t)
	base, ctx, errs := domEnv(t, Options{})
	var out string
	probe := `(function(){
	  const cards = document.querySelectorAll("#bd-sprints .bd-sprint");
	  const q = document.getElementById("bd-filter-q");
	  window.__sibling = cards[1];
	  window.__changed = cards[0];
	  q.focus(); q.value = "alp"; q.dispatchEvent(new Event("input", {bubbles:true}));
	  applyDiff([{kind:"story", key:"s101a", op:"upsert", sprint_id:101,
	    value:{id:"s101a", number:1, title:"renamed story", status:"doing", sprint_id:101}}]);
	  return JSON.stringify({
	    transport: document.documentElement.dataset.boardTransport,
	    changedSame: document.querySelectorAll("#bd-sprints .bd-sprint")[0] === window.__changed,
	    siblingSame: document.querySelectorAll("#bd-sprints .bd-sprint")[1] === window.__sibling,
	    focusKept: document.activeElement === q, query: q.value,
	    sprintText: document.querySelectorAll("#bd-sprints .bd-sprint")[0].textContent.includes("101"),
	  });
	})()`
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		chromedp.WaitVisible(`#bd-sprints .bd-sprint`, chromedp.ByQuery),
		chromedp.Evaluate(probe, &out),
	); err != nil {
		t.Fatal(err)
	}
	var v struct {
		Transport   string `json:"transport"`
		ChangedSame bool   `json:"changedSame"`
		SiblingSame bool   `json:"siblingSame"`
		FocusKept   bool   `json:"focusKept"`
		Query       string `json:"query"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("probe: %v (%s)", err, out)
	}
	if v.Transport != "streaming" {
		t.Errorf("transport = %q, want streaming", v.Transport)
	}
	if v.ChangedSame {
		t.Error("the changed story's sprint card was not patched")
	}
	if !v.SiblingSame {
		t.Error("a sibling sprint card was replaced by one story difference")
	}
	if !v.FocusKept || v.Query != "alp" {
		t.Errorf("focused filter input disturbed: focus=%v value=%q", v.FocusKept, v.Query)
	}
	assertNoJSErrors(t, "stream diff patch", errs())
}

// U1's rule under the stream: a Needs-you row being edited is never
// replaced, even when its own request's difference arrives.
func TestDOMStreamDiffNeverReplacesEditedNeedRow(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	r := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Review the lifted specs",
		Options: []ask.ApprovalOption{{ID: "accept", Name: "Accept"}}, Recommend: "accept"})
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodGet && req.URL.Path == "/api/sprint/stream" {
				// Serve one patched snapshot over the stream, then hold it
				// open: the page renders the answerable Needs-you row from it.
				rec := newRecorder(next, clonePath(req, "/api/sprint"))
				var v map[string]any
				_ = json.Unmarshal(rec.Body.Bytes(), &v)
				v["can_answer"] = true
				raw, _ := json.Marshal(map[string]any{"type": "snapshot", "seq": 1, "board": v})
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", raw)
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				<-req.Context().Done()
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	var out string
	probe := fmt.Sprintf(`(function(){
	  const row = document.querySelector("#bd-needs .bd-need");
	  const input = row.querySelector("input[type=text]");
	  window.__row = row;
	  input.focus(); input.value = "half-typed reason";
	  applyDiff([{kind:"need", key:%q, op:"upsert",
	    value:{id:%q, short:%q, kind:"decision", title:"changed title", state:"open", urgency:"", human:"x", answer:"x"}}]);
	  return JSON.stringify({
	    same: document.querySelector("#bd-needs .bd-need") === window.__row,
	    focus: document.activeElement === input, value: input.value,
	  });
	})()`, r.ID, r.ID, r.ID[:min(8, len(r.ID))])
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		chromedp.WaitVisible(`#bd-needs .bd-need input[type=text]`, chromedp.ByQuery),
		chromedp.Evaluate(probe, &out),
	); err != nil {
		t.Fatal(err)
	}
	var v struct {
		Same  bool   `json:"same"`
		Focus bool   `json:"focus"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("probe: %v (%s)", err, out)
	}
	if !v.Same || !v.Focus || v.Value != "half-typed reason" {
		t.Errorf("edited need row disturbed: %+v", v)
	}
	assertNoJSErrors(t, "stream need patch", errs())
}

// On disconnect the page reconnects (with backoff) and resyncs from a
// fresh snapshot: the first connection is closed after one frame, the
// second is the real stream, and the cards (re)render from it.
func TestDOMStreamReconnectResyncs(t *testing.T) {
	stubFilterBoard(t)
	var attempts atomic.Int32
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/api/sprint/stream" && attempts.Add(1) == 1 {
				// One snapshot frame, then hang up.
				rec := newRecorder(next, clonePath(req, "/api/sprint"))
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "event: snapshot\ndata: {\"type\":\"snapshot\",\"seq\":1,\"board\":%s}\n\n", strings.TrimSpace(rec.Body.String()))
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		chromedp.WaitVisible(`#bd-sprints .bd-sprint`, chromedp.ByQuery),
		chromedp.Poll(`document.documentElement.dataset.boardTransport === "streaming" && document.querySelectorAll("#bd-sprints .bd-sprint").length >= 4`, nil),
	); err != nil {
		t.Fatal(err)
	}
	if n := attempts.Load(); n < 2 {
		t.Errorf("stream attempts = %d, want a reconnect after the hang-up", n)
	}
	assertNoJSErrors(t, "stream reconnect", errs())
}

// If the stream cannot be opened, the existing poll is the fallback —
// and it starts only then: while streaming, /api/sprint is never polled.
func TestDOMStreamFallbackPollOnlyWhenStreamFails(t *testing.T) {
	stubFilterBoard(t)
	var polls, streams atomic.Int32
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch req.URL.Path {
			case "/api/sprint/stream":
				streams.Add(1)
				http.Error(w, "no stream", http.StatusInternalServerError)
				return
			case "/api/sprint":
				polls.Add(1)
			}
			next.ServeHTTP(w, req)
		})
	})
	var transport string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		chromedp.WaitVisible(`#bd-sprints .bd-sprint`, chromedp.ByQuery),
		chromedp.Evaluate(`document.documentElement.dataset.boardTransport`, &transport),
	); err != nil {
		t.Fatal(err)
	}
	if transport != "polling" {
		t.Errorf("transport = %q, want polling after the stream failed to open", transport)
	}
	if streams.Load() != 1 || polls.Load() < 1 {
		t.Errorf("streams=%d polls=%d, want the fallback poll after exactly one failed open", streams.Load(), polls.Load())
	}
	assertNoJSErrors(t, "stream fallback", errs())

	// And the converse: a working stream never starts the poll.
	stubFilterBoard(t)
	var polls2 atomic.Int32
	base2, ctx2, errs2 := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/api/sprint" {
				polls2.Add(1)
			}
			next.ServeHTTP(w, req)
		})
	})
	if err := chromedp.Run(ctx2,
		chromedp.Navigate(base2+"/sprint/"),
		chromedp.WaitVisible(`#bd-sprints .bd-sprint`, chromedp.ByQuery),
		chromedp.Sleep(1200*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	if polls2.Load() != 0 {
		t.Errorf("/api/sprint polled %d times while streaming; the two must never run at once", polls2.Load())
	}
	assertNoJSErrors(t, "stream no-poll", errs2())
}
