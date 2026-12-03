// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/board"
)

func seedBoardCache(s *server, b *board.Board) {
	s.boards.mu.Lock()
	s.boards.board, s.boards.at = b, time.Now()
	s.boards.mu.Unlock()
}

// readSSEFrame reads one `event:`/`data:` frame.
func readSSEFrame(r *bufio.Reader) (string, []byte, error) {
	var typ string
	var data strings.Builder
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return "", nil, err
		}
		if line == "\n" {
			if data.Len() > 0 {
				return typ, []byte(data.String()), nil
			}
			continue
		}
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			typ = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(line, "data: "); ok {
			data.WriteString(strings.TrimSpace(v))
		}
	}
}

func readSSE(t *testing.T, r *bufio.Reader) (string, []byte) {
	t.Helper()
	typ, data, err := readSSEFrame(r)
	if err != nil {
		t.Fatalf("read SSE: %v", err)
	}
	return typ, data
}

// A state change produces exactly one diff event, keyed by the record
// that changed — and no second event while nothing else changes.
func TestBoardStreamSnapshotThenOneDiff(t *testing.T) {
	orig := boardStreamTick
	boardStreamTick = 20 * time.Millisecond
	t.Cleanup(func() { boardStreamTick = orig })

	h, s := newBoardTestServer(t)
	seedBoardCache(s, fakeBoard(t))
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/sprint/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream = %d %q, want 200 text/event-stream", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	r := bufio.NewReader(resp.Body)
	typ, data := readSSE(t, r)
	if typ != "snapshot" {
		t.Fatalf("first event = %q, want snapshot", typ)
	}
	var snap boardStreamEvent
	if err := json.Unmarshal(data, &snap); err != nil || snap.Board == nil || len(snap.Board.Sprints) != 1 {
		t.Fatalf("snapshot = %v %+v", err, snap.Board)
	}

	changed := fakeBoard(t)
	changed.Sprints[0].Title = "renamed live sprint"
	seedBoardCache(s, changed)

	typ, data = readSSE(t, r)
	if typ != "diff" {
		t.Fatalf("second event = %q, want diff", typ)
	}
	var diff boardStreamEvent
	if err := json.Unmarshal(data, &diff); err != nil {
		t.Fatalf("diff JSON: %v", err)
	}
	if len(diff.Changes) != 1 || diff.Changes[0].Kind != "sprint" || diff.Changes[0].Key != "1" || diff.Changes[0].Op != "upsert" {
		t.Fatalf("changes = %+v, want one sprint:1 upsert", diff.Changes)
	}
	if !strings.Contains(string(diff.Changes[0].Value), "renamed live sprint") {
		t.Errorf("diff value lacks the new title: %s", diff.Changes[0].Value)
	}

	// No state change, no further event.
	done := make(chan string, 1)
	go func() {
		typ, _, _ := readSSEFrame(r)
		done <- typ
	}()
	select {
	case got := <-done:
		t.Errorf("unexpected extra event %q with no state change", got)
	case <-time.After(300 * time.Millisecond):
	}
}

// The stream refuses exactly who the board API refuses: same gate, no
// second check that could disagree with it.
func TestBoardStreamUnauthorizedRefused(t *testing.T) {
	_, h, closer, err := newHandler(Options{Ctx: context.Background(), RequireLogin: true})
	if err != nil {
		t.Fatalf("newHandler: %v", err)
	}
	t.Cleanup(func() { _ = closer() })
	for _, path := range []string{"/api/sprint/stream", "/api/sprint"} {
		w := do(h, "GET", path, "192.0.2.10:5555", nil)
		if w.Code != http.StatusForbidden {
			t.Errorf("GET %s unauthenticated = %d, want 403 (body %q)", path, w.Code, w.Body.String())
		}
	}
	// (With RequireLogin on, the ungated-loopback row is off — that is
	// the gate's own rule, and it applies to the stream unchanged. The
	// admitted-loopback open is covered by the snapshot test above.)
}

// Volatile counters alone (a lane card's elapsed seconds, a request's
// age) must not produce a difference: they change on every read and
// would turn the stream back into a full re-render.
func TestDiffBoardViewsKeysAndIgnoresVolatile(t *testing.T) {
	prev := boardView{
		Sprints: []board.Sprint{{ID: 7, Title: "s", Column: "doing"}},
		Todos:   []board.Todo{{ID: "story-1", Title: "old", Status: "todo", SprintID: 7}},
		Runs:    []board.Run{{ID: 3, Repo: "yoke", State: "working"}},
		Lanes:   []board.Lane{{ID: "working", Cards: []board.Card{{Layer: "run", ID: "3", State: "working", Elapsed: 10}}}},
	}
	next := prev
	next.Todos = []board.Todo{{ID: "story-1", Title: "new title", Status: "doing", SprintID: 7}}
	next.Lanes = []board.Lane{{ID: "working", Cards: []board.Card{{Layer: "run", ID: "3", State: "working", Elapsed: 99}}}}
	changes := diffBoardViews(prev, next)
	if len(changes) != 1 || changes[0].Kind != "story" || changes[0].Key != "story-1" || changes[0].SprintID != 7 {
		t.Fatalf("changes = %+v, want one story:story-1 diff (elapsed alone must not diff)", changes)
	}

	removed := diffBoardViews(next, boardView{})
	kinds := map[string]bool{}
	for _, c := range removed {
		if c.Op != "remove" {
			t.Errorf("change %+v against an empty board, want remove", c)
		}
		kinds[c.Kind] = true
	}
	for _, want := range []string{"sprint", "story", "run", "card"} {
		if !kinds[want] {
			t.Errorf("removals lack kind %q: %+v", want, removed)
		}
	}
}
