// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
)

type todayStreamFeed struct {
	mu     sync.Mutex
	record string
	reads  atomic.Int32
	fail   atomic.Bool
}

func (f *todayStreamFeed) set(record string) { f.mu.Lock(); f.record = record; f.mu.Unlock() }

func (f *todayStreamFeed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/data.json" {
		http.NotFound(w, r)
		return
	}
	f.reads.Add(1)
	if f.fail.Load() {
		http.Error(w, "busy", http.StatusBadGateway)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _ = w.Write([]byte(f.record))
}

func todayRecordFor(at, stats, title string) string {
	return fmt.Sprintf(`{"generated_at":%q,"last_seen":%q,"stats":%q,"sections":[{"id":"work","items":[{"id":"t1","title":%q}]}]}`, at, at, stats, title)
}

func fastTodayStream(t *testing.T) {
	t.Helper()
	tick, age := todayStreamTick, todayRecordMaxAge
	todayStreamTick, todayRecordMaxAge = 10*time.Millisecond, 40*time.Millisecond
	t.Cleanup(func() {
		// Wait for hub readers to notice the last page has gone and stop,
		// so restoring the timings cannot race a running reader.
		time.Sleep(1500 * time.Millisecond)
		todayStreamTick, todayRecordMaxAge = tick, age
	})
}

type todayStreamClient struct {
	events chan todayStreamEvent
	stop   context.CancelFunc
}

func openTodayStream(t *testing.T, base string) todayStreamClient {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/stream", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if ct := res.Header.Get("Content-Type"); res.StatusCode != http.StatusOK || ct != "text/event-stream" {
		cancel()
		t.Fatalf("stream = %d %s", res.StatusCode, ct)
	}
	c := todayStreamClient{events: make(chan todayStreamEvent, 64), stop: cancel}
	go func() {
		defer close(c.events)
		defer res.Body.Close()
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			if raw, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				var ev todayStreamEvent
				if json.Unmarshal([]byte(raw), &ev) == nil {
					c.events <- ev
				}
			}
		}
	}()
	t.Cleanup(cancel)
	return c
}

func (c todayStreamClient) next(t *testing.T) todayStreamEvent {
	t.Helper()
	select {
	case ev, ok := <-c.events:
		if !ok {
			t.Fatal("stream closed")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	return todayStreamEvent{}
}

func (c todayStreamClient) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case ev := <-c.events:
		t.Fatalf("unexpected event %+v", ev)
	case <-time.After(d):
	}
}

func TestTodayStreamSendsOnlyWhatChanged(t *testing.T) {
	fastTodayStream(t)
	feed := &todayStreamFeed{record: todayRecordFor("1", "1 agent live", "one")}
	srv := httptest.NewServer((&server{}).todayFrameHandler(feed))
	defer srv.Close()
	c := openTodayStream(t, srv.URL)
	if ev := c.next(t); ev.Type != "record" || !strings.Contains(string(ev.Record), `"one"`) || ev.Stats != "1 agent live" {
		t.Fatalf("first event = %+v", ev)
	}
	// Only the times moved: nothing to say.
	feed.set(todayRecordFor("2", "1 agent live", "one"))
	c.quiet(t, 200*time.Millisecond)
	// The live counts moved: the status line only, no record.
	feed.set(todayRecordFor("3", "2 agents live", "one"))
	if ev := c.next(t); ev.Type != "status" || ev.Stats != "2 agents live" || ev.Record != nil {
		t.Fatalf("counts = %+v", ev)
	}
	feed.set(todayRecordFor("4", "2 agents live", "two"))
	if ev := c.next(t); ev.Type != "record" || !strings.Contains(string(ev.Record), `"two"`) {
		t.Fatalf("new row = %+v", ev)
	}
	// A failed read keeps the last good record on the page.
	feed.fail.Store(true)
	c.quiet(t, 200*time.Millisecond)
}

func TestTodayStreamReadsOnceForAllPagesAndStops(t *testing.T) {
	fastTodayStream(t)
	todayRecordMaxAge = time.Hour
	feed := &todayStreamFeed{record: todayRecordFor("1", "", "one")}
	srv := httptest.NewServer((&server{}).todayFrameHandler(feed))
	defer srv.Close()
	var clients []todayStreamClient
	for range 5 {
		clients = append(clients, openTodayStream(t, srv.URL))
	}
	for _, c := range clients {
		c.next(t)
	}
	if n := feed.reads.Load(); n != 1 {
		t.Fatalf("5 pages caused %d reads, want 1", n)
	}
	for _, c := range clients {
		c.stop()
	}
	time.Sleep(100 * time.Millisecond)
	todayRecordMaxAge = time.Millisecond
	time.Sleep(150 * time.Millisecond)
	if n := feed.reads.Load(); n != 1 {
		t.Fatalf("%d reads with no page open", n-1)
	}
}

// One change reaches three pages with one read, even when the read is slow
// enough for the pages' timers to overlap.
func TestTodayStreamOneReadPerChangeForAllPages(t *testing.T) {
	fastTodayStream(t)
	feed := &todayStreamFeed{record: todayRecordFor("1", "", "one")}
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(30 * time.Millisecond)
		feed.ServeHTTP(w, r)
	})
	srv := httptest.NewServer((&server{}).todayFrameHandler(slow))
	defer srv.Close()
	var clients []todayStreamClient
	for range 3 {
		clients = append(clients, openTodayStream(t, srv.URL))
	}
	for _, c := range clients {
		c.next(t)
	}
	if n := feed.reads.Load(); n != 1 {
		t.Fatalf("3 pages caused %d reads, want 1", n)
	}
	feed.set(todayRecordFor("2", "", "two"))
	for _, c := range clients {
		if ev := c.next(t); ev.Type != "record" {
			t.Fatalf("change event = %+v", ev)
		}
	}
	if n := feed.reads.Load(); n != 2 {
		t.Fatalf("one change caused %d total reads, want 2", n)
	}
}

func TestTodayRecordPartsSplitsCountsFromContent(t *testing.T) {
	canon1, stats1, ok1 := todayRecordParts([]byte(todayRecordFor("1", "1 agent live", "one")))
	canon2, stats2, ok2 := todayRecordParts([]byte(todayRecordFor("2", "2 agents live", "one")))
	canon3, _, ok3 := todayRecordParts([]byte(todayRecordFor("3", "2 agents live", "two")))
	if !ok1 || !ok2 || !ok3 {
		t.Fatal("record did not parse")
	}
	if canon1 != canon2 {
		t.Fatal("counts or times changed the content identity")
	}
	if stats1 == stats2 {
		t.Fatal("status line did not move with the counts")
	}
	if canon2 == canon3 {
		t.Fatal("a changed row kept the old content identity")
	}
	if _, _, ok := todayRecordParts([]byte("{")); ok {
		t.Fatal("broken record parsed")
	}
}

// The stream keeps the boundary of the page it feeds: a request through the
// hosted relay is passed on as before and never opens it.
func TestTodayStreamIsLocalOnly(t *testing.T) {
	feed := &todayStreamFeed{record: todayRecordFor("1", "", "one")}
	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	req.Header.Set(coopauth.HdrForwardedPrefix, "/matrix/h/host/app/today")
	rec := httptest.NewRecorder()
	(&server{}).todayFrameHandler(feed).ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || feed.reads.Load() != 0 {
		t.Fatalf("relayed stream = %d, %d reads", rec.Code, feed.reads.Load())
	}
}
