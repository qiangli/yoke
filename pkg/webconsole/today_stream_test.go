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
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/atlas"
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
	// Hubs capture their timings when made, so restoring the package
	// timings here cannot race a reader that is still running.
	t.Cleanup(func() { todayStreamTick, todayRecordMaxAge = tick, age })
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

// slowTodayFeed never answers while it hangs: every read of it ends at the
// hub's own time limit, as on an overloaded computer.
type slowTodayFeed struct {
	todayStreamFeed
	hang atomic.Bool
}

func (f *slowTodayFeed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/data.json" && f.hang.Load() {
		f.reads.Add(1)
		<-r.Context().Done()
		http.Error(w, "late", http.StatusBadGateway)
		return
	}
	f.todayStreamFeed.ServeHTTP(w, r)
}

func fastTodayRetry(t *testing.T, timeout, first, most time.Duration) {
	t.Helper()
	fastTodayStream(t)
	a, b, c := todayReadTimeout, todayRetryFirst, todayRetryMax
	todayReadTimeout, todayRetryFirst, todayRetryMax = timeout, first, most
	t.Cleanup(func() { todayReadTimeout, todayRetryFirst, todayRetryMax = a, b, c })
}

func waitTodayReads(t *testing.T, f *slowTodayFeed, n int32) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); f.reads.Load() < n; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d reads, want %d", f.reads.Load(), n)
		}
	}
}

// registeredToday serves feed the way the console normally serves Today: as
// a registered app, whose handler is built again for every request.
func registeredToday(t *testing.T, feed http.Handler) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(feed)
	t.Cleanup(up.Close)
	u, err := url.Parse(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	s := &server{liveRegistered: true}
	panels := []Panel{{Name: "today", Path: "/today/", Source: "registered", Mode: atlas.WebProxy, Port: port, Available: true}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.handleRoot(w, r.WithContext(context.WithValue(r.Context(), registeredPanelsKey{}, panels)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A read that always times out is not started again at the next tick.
func TestTodayStreamWaitsAfterTimedOutRead(t *testing.T) {
	fastTodayRetry(t, 20*time.Millisecond, time.Hour, time.Hour)
	feed := &slowTodayFeed{}
	feed.hang.Store(true)
	srv := httptest.NewServer((&server{}).todayFrameHandler(feed))
	defer srv.Close()
	openTodayStream(t, srv.URL)
	waitTodayReads(t, feed, 1)
	time.Sleep(400 * time.Millisecond)
	if n := feed.reads.Load(); n != 1 {
		t.Fatalf("%d reads while the first timed-out read should still be waited for", n)
	}
}

// The wait doubles up to its cap, and a good read resets it.
func TestTodayStreamBackoffGrowsAndResets(t *testing.T) {
	fastTodayRetry(t, time.Second, 5*time.Second, 60*time.Second)
	feed := &slowTodayFeed{}
	feed.fail.Store(true)
	h := newTodayStreamHub(feed)
	h.template = httptest.NewRequest(http.MethodGet, "/stream", nil)
	step := func() time.Duration {
		t.Helper()
		h.retryAt, h.fetched = time.Time{}, time.Time{}
		before := time.Now()
		h.refresh()
		if h.retryAt.IsZero() {
			return 0
		}
		return h.retryAt.Sub(before).Round(time.Second)
	}
	for i, want := range []time.Duration{5, 10, 20, 40, 60, 60} {
		if got := step(); got != want*time.Second {
			t.Fatalf("wait after failure %d = %s, want %ds", i+1, got, want)
		}
	}
	feed.set("{")
	feed.fail.Store(false)
	if got := step(); got != 60*time.Second {
		t.Fatalf("an unreadable record did not count as a failure: wait %s", got)
	}
	feed.set(todayRecordFor("1", "", "one"))
	if got := step(); got != 0 {
		t.Fatalf("wait after a good read = %s", got)
	}
	feed.fail.Store(true)
	if got := step(); got != 5*time.Second {
		t.Fatalf("first wait after a good read = %s", got)
	}
}

// Reloading the page neither starts a read during the wait nor leaves the
// new page empty: it gets the last good record at once.
func TestTodayStreamReloadKeepsBackoff(t *testing.T) {
	fastTodayRetry(t, 20*time.Millisecond, time.Hour, time.Hour)
	feed := &slowTodayFeed{}
	feed.set(todayRecordFor("1", "", "one"))
	srv := registeredToday(t, feed)
	c := openTodayStream(t, srv.URL+"/today")
	c.next(t)
	feed.hang.Store(true)
	good := feed.reads.Load()
	waitTodayReads(t, feed, good+1)
	time.Sleep(100 * time.Millisecond)
	failed := feed.reads.Load()
	for range 5 {
		c.stop()
		time.Sleep(30 * time.Millisecond)
		c = openTodayStream(t, srv.URL+"/today")
		if ev := c.next(t); ev.Type != "record" || !strings.Contains(string(ev.Record), `"one"`) {
			t.Fatalf("reloaded page got %+v", ev)
		}
	}
	if n := feed.reads.Load(); n != failed {
		t.Fatalf("5 reloads started %d reads during the wait", n-failed)
	}
}

// Once the wait is over the stream recovers by itself.
func TestTodayStreamRecoversAfterTimeouts(t *testing.T) {
	fastTodayRetry(t, 20*time.Millisecond, 20*time.Millisecond, 40*time.Millisecond)
	feed := &slowTodayFeed{}
	feed.set(todayRecordFor("1", "", "one"))
	feed.hang.Store(true)
	srv := registeredToday(t, feed)
	c := openTodayStream(t, srv.URL+"/today")
	waitTodayReads(t, feed, 3)
	feed.hang.Store(false)
	if ev := c.next(t); ev.Type != "record" || !strings.Contains(string(ev.Record), `"one"`) {
		t.Fatalf("after recovery = %+v", ev)
	}
}

// Two people never share a record, however the app is mounted.
func TestTodayStreamHubIsPerCaller(t *testing.T) {
	s := &server{}
	a := httptest.NewRequest(http.MethodGet, "/stream", nil)
	b := withPrincipal(a, "someone-else")
	if s.todayStream(a, nil) != s.todayStream(a, nil) {
		t.Fatal("the same caller got a second reader")
	}
	if s.todayStream(a, nil) == s.todayStream(b, nil) {
		t.Fatal("two callers share one reader")
	}
}

// The proxy gives up a half-sent answer by panicking; in the hub's own
// goroutine that would end the whole console.
func TestTodayStreamSurvivesAbortedRead(t *testing.T) {
	fastTodayRetry(t, time.Second, time.Hour, time.Hour)
	h := newTodayStreamHub(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	h.template = httptest.NewRequest(http.MethodGet, "/stream", nil)
	h.refresh()
	if h.reading || h.retryAt.IsZero() {
		t.Fatalf("aborted read: reading=%v retryAt=%v", h.reading, h.retryAt)
	}
}

// Review 2 #1: a panic other than the proxy's own abort signal (a nil
// dereference in the shaped app, a different proxy failure) used to escape
// readRecord too, which would end the whole process when it happened inside
// run's own goroutine. It must count as a failed read, the same as an abort.
func TestTodayStreamSurvivesOtherPanic(t *testing.T) {
	fastTodayRetry(t, time.Second, time.Hour, time.Hour)
	h := newTodayStreamHub(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom: not an abort") }))
	h.template = httptest.NewRequest(http.MethodGet, "/stream", nil)
	h.refresh()
	if h.reading || h.retryAt.IsZero() {
		t.Fatalf("other panic: reading=%v retryAt=%v", h.reading, h.retryAt)
	}
}

// panicOnceTodayFeed panics on its first read, not with http.ErrAbortHandler,
// then serves normally - the shaped-app-bug case the review names.
type panicOnceTodayFeed struct {
	todayStreamFeed
	panicked atomic.Bool
}

func (f *panicOnceTodayFeed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/data.json" && f.panicked.CompareAndSwap(false, true) {
		panic("boom: not an abort")
	}
	f.todayStreamFeed.ServeHTTP(w, r)
}

// Before the fix, an unrecovered non-abort panic inside run's goroutine left
// h.running stuck true with the goroutine dead: every later subscriber found
// "already running" and the hub never read again. Here the goroutine must
// survive the panicking read and go on to serve the next one.
func TestTodayStreamHubSurvivesNonAbortPanicAndKeepsReading(t *testing.T) {
	fastTodayRetry(t, time.Second, 20*time.Millisecond, 20*time.Millisecond)
	feed := &panicOnceTodayFeed{todayStreamFeed: todayStreamFeed{record: todayRecordFor("1", "", "one")}}
	srv := httptest.NewServer((&server{}).todayFrameHandler(feed))
	defer srv.Close()
	c := openTodayStream(t, srv.URL)
	if ev := c.next(t); ev.Type != "record" || !strings.Contains(string(ev.Record), `"one"`) {
		t.Fatalf("after the panicking read recovered = %+v", ev)
	}
}

// Review 2 #5: a hub made for a distinct caller must not sit forever once
// nobody is listening and nobody asks again.
func TestTodayStreamEvictsIdleHubs(t *testing.T) {
	evict := todayHubIdleEvict
	todayHubIdleEvict = 200 * time.Millisecond
	t.Cleanup(func() { todayHubIdleEvict = evict })

	hubs := map[string]*todayStreamHub{}
	idle := newTodayStreamHub(nil)
	idle.idleAt = time.Now().Add(-time.Hour)
	hubs["idle"] = idle

	fresh := newTodayStreamHub(nil)
	fresh.idleAt = time.Now()
	hubs["fresh"] = fresh

	running := newTodayStreamHub(nil)
	running.running = true
	running.idleAt = time.Now().Add(-time.Hour) // stale from an earlier idle spell
	hubs["running"] = running

	never := newTodayStreamHub(nil) // never yet gone idle: idleAt is zero
	hubs["never"] = never

	evictIdleTodayStreams(hubs, time.Now())
	if _, ok := hubs["idle"]; ok {
		t.Fatal("an idle hub past the threshold was not evicted")
	}
	for _, key := range []string{"fresh", "running", "never"} {
		if _, ok := hubs[key]; !ok {
			t.Fatalf("%q should not have been evicted", key)
		}
	}
}
