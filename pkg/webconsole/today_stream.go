// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// todayStreamTick is how often the shared reader checks whether its cached
// record has aged out; todayRecordMaxAge is how long one read is shared by
// every open page. Tests shorten both.
var (
	todayStreamTick   = time.Second
	todayRecordMaxAge = 15 * time.Second
	todayReadTimeout  = 10 * time.Second
)

// After a failed read the hub waits todayRetryFirst before the next one, twice
// as long after each further failure, and never longer than todayRetryMax.
var (
	todayRetryFirst = 5 * time.Second
	todayRetryMax   = time.Minute
)

// todayStreamMaxAge bounds one stream so a reconnect re-checks access.
const todayStreamMaxAge = 10 * time.Minute

// todayHubIdleEvict is how long an idle hub (no subscribers, not reading)
// sits in todayStreams.hubs before a later call forgets it. Without this a
// hub made for every distinct caller (rotating cloud users, paired devices)
// never leaves the map, growing it without bound over months. Tests shorten
// it.
var todayHubIdleEvict = 10 * time.Minute

// todayStreamEvent is one server-sent event: a full record, or only the
// status line when nothing but the live counts moved.
type todayStreamEvent struct {
	Type   string          `json:"type"`
	Record json.RawMessage `json:"record,omitempty"`
	Stats  string          `json:"stats,omitempty"`
}

// todayStreamHub shares one read of the feed record across every open page.
// It reads only while at least one page is listening, but outlives the pages,
// so a reload keeps the last good record and the wait after a failed read.
// The shared read is
// made with a copy of a gated subscriber's own request (same mount, same
// sign-in, same headers), never with a synthesized bare request: every page
// behind this mount belongs to the one signed-in owner, and a relayed
// request never reaches the stream at all (see todayFrameHandler).
type todayStreamHub struct {
	// Timings are captured when the hub is made, so a test that shortens
	// the package timings and later restores them never races a reader
	// that is still running.
	tick        time.Duration
	maxAge      time.Duration
	readTimeout time.Duration
	retryFirst  time.Duration
	retryMax    time.Duration

	mu       sync.Mutex
	subs     map[chan todayStreamEvent]struct{}
	next     http.Handler
	running  bool
	reading  bool
	idleAt   time.Time // zero while running or never yet gone idle
	template *http.Request
	record   json.RawMessage
	canon    string
	stats    string
	fetched  time.Time
	haveGood bool
	failures int       // failed reads since the last good one
	retryAt  time.Time // no read before this, whoever asks
}

// todayStreams holds one hub per caller. It lives on the server because a
// registered app's handler is built again for every request.
type todayStreams struct {
	mu   sync.Mutex
	hubs map[string]*todayStreamHub
}

// todayStream returns the caller's hub, reading through next from now on.
// The key is everything that names the caller, so a record read for one
// person or device is never sent to another.
func (s *server) todayStream(r *http.Request, next http.Handler) *todayStreamHub {
	user, via := s.userOf(r)
	principal, _ := PrincipalFromRequest(r)
	key := strings.Join([]string{via, user, principal}, "\x00")
	s.todayStreams.mu.Lock()
	defer s.todayStreams.mu.Unlock()
	evictIdleTodayStreams(s.todayStreams.hubs, time.Now())
	h := s.todayStreams.hubs[key]
	if h == nil {
		h = newTodayStreamHub(next)
		if s.todayStreams.hubs == nil {
			s.todayStreams.hubs = map[string]*todayStreamHub{}
		}
		s.todayStreams.hubs[key] = h
	}
	h.mu.Lock()
	h.next = next
	h.mu.Unlock()
	return h
}

// evictIdleTodayStreams forgets a hub that has had no subscriber for at
// least todayHubIdleEvict: idleAt is set only when run's loop finds the last
// subscriber gone, and cleared (by subscribe starting run again) the moment
// a new one arrives, so a hub never leaves while anyone could still reach it.
func evictIdleTodayStreams(hubs map[string]*todayStreamHub, now time.Time) {
	for key, h := range hubs {
		h.mu.Lock()
		idle := !h.running && !h.idleAt.IsZero() && now.Sub(h.idleAt) >= todayHubIdleEvict
		h.mu.Unlock()
		if idle {
			delete(hubs, key)
		}
	}
}

// todayCaptureWriter is a minimal in-memory http.ResponseWriter for the
// hub's internal read of the feed handler.
type todayCaptureWriter struct {
	header http.Header
	body   bytes.Buffer
	code   int
}

func (w *todayCaptureWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *todayCaptureWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
}

func (w *todayCaptureWriter) Write(p []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.body.Write(p)
}

func newTodayStreamHub(next http.Handler) *todayStreamHub {
	return &todayStreamHub{
		next:        next,
		subs:        map[chan todayStreamEvent]struct{}{},
		tick:        todayStreamTick,
		maxAge:      todayRecordMaxAge,
		readTimeout: todayReadTimeout,
		retryFirst:  todayRetryFirst,
		retryMax:    todayRetryMax,
	}
}

// todayRecordParts splits a feed record into the part that is content
// (everything but the moving times and live counts) and its status line.
func todayRecordParts(raw []byte) (canon string, stats string, ok bool) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return "", "", false
	}
	if s, err := json.Marshal(doc["stats"]); err == nil && len(doc["stats"]) > 0 {
		_ = json.Unmarshal(doc["stats"], &stats)
		_ = s
	}
	delete(doc, "generated_at")
	delete(doc, "last_seen")
	delete(doc, "stats")
	b, err := json.Marshal(doc)
	if err != nil {
		return "", "", false
	}
	return string(b), stats, true
}

func (h *todayStreamHub) readRecord() (raw []byte, ok bool) {
	h.mu.Lock()
	tpl, next := h.template, h.next
	h.mu.Unlock()
	if tpl == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(tpl.Context()), h.readTimeout)
	defer cancel()
	req := tpl.Clone(ctx)
	u := *req.URL
	u.Path = "/data.json"
	u.RawQuery = ""
	req.URL = &u
	req.Method = http.MethodGet
	rec := &todayCaptureWriter{}
	// The proxy aborts by panicking when the time limit cuts an answer short;
	// any other panic (a bug in the shaped app, a different proxy failure) is
	// just as unrecoverable from here. Either way this call runs inside the
	// hub's own long-lived goroutine (run), never inside the request that
	// asked for it: letting it escape would kill that goroutine without ever
	// clearing h.running, leaving the hub dead for good, or (unrecovered)
	// bring the whole process down. Count every panic as a failed read.
	defer func() {
		if p := recover(); p != nil {
			if p != http.ErrAbortHandler {
				slog.Error("today stream: read panicked; counting as a failed read", "err", p)
			}
			raw, ok = nil, false
		}
	}()
	next.ServeHTTP(rec, req)
	if rec.code != http.StatusOK {
		return nil, false
	}
	return rec.body.Bytes(), true
}

// refresh reads once when the cache has aged out and broadcasts what changed.
// A failed read keeps the last good record, says nothing, and puts off the
// next read, longer after each failure in a row.
func (h *todayStreamHub) refresh() {
	h.mu.Lock()
	if h.reading {
		h.mu.Unlock()
		return
	}
	if time.Now().Before(h.retryAt) || h.haveGood && time.Since(h.fetched) < h.maxAge {
		h.mu.Unlock()
		return
	}
	// One read at a time, however many pages or timers ask for one.
	h.reading = true
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.reading = false
		h.mu.Unlock()
	}()

	raw, ok := h.readRecord()
	var canon, stats string
	if ok {
		canon, stats, ok = todayRecordParts(raw)
	}

	h.mu.Lock()
	if !ok {
		wait := h.retryFirst
		for i := 0; i < h.failures && wait < h.retryMax; i++ {
			wait *= 2
		}
		h.failures++
		h.retryAt = time.Now().Add(min(wait, h.retryMax))
		h.mu.Unlock()
		return
	}
	h.failures, h.retryAt = 0, time.Time{}
	var ev *todayStreamEvent
	switch {
	case !h.haveGood || canon != h.canon:
		cp := make(json.RawMessage, len(raw))
		copy(cp, raw)
		e := todayStreamEvent{Type: "record", Record: cp, Stats: stats}
		ev = &e
	case stats != h.stats:
		e := todayStreamEvent{Type: "status", Stats: stats}
		ev = &e
	}
	h.record = make(json.RawMessage, len(raw))
	copy(h.record, raw)
	h.canon, h.stats, h.fetched, h.haveGood = canon, stats, time.Now(), true
	subs := make([]chan todayStreamEvent, 0, len(h.subs))
	for ch := range h.subs {
		subs = append(subs, ch)
	}
	h.mu.Unlock()

	if ev == nil {
		return
	}
	for _, ch := range subs {
		select {
		case ch <- *ev:
		default: // a stalled page must not hold up the others
		}
	}
}

func (h *todayStreamHub) run() {
	t := time.NewTicker(h.tick)
	defer t.Stop()
	for range t.C {
		h.mu.Lock()
		if len(h.subs) == 0 {
			// In one step with the check: a page that subscribes now
			// starts a new reader instead of trusting this one.
			h.running = false
			h.idleAt = time.Now()
			h.mu.Unlock()
			return
		}
		h.mu.Unlock()
		h.refresh()
	}
}

func (h *todayStreamHub) subscribe(r *http.Request) chan todayStreamEvent {
	ch := make(chan todayStreamEvent, 16)
	h.mu.Lock()
	// Refresh the read template on each subscribe, so the shared read
	// always depends on a current gated page rather than the first one.
	tpl := r.Clone(context.WithoutCancel(r.Context()))
	h.template = tpl
	h.subs[ch] = struct{}{}
	start := !h.running
	h.running = true
	if h.haveGood {
		// Under the lock, so a newer record cannot arrive before it.
		ch <- todayStreamEvent{Type: "record", Record: h.record, Stats: h.stats}
	}
	h.mu.Unlock()
	if start {
		go h.run()
	}
	go h.refresh() // at once, unless a read is fresh, running or put off
	return ch
}

func (h *todayStreamHub) unsubscribe(ch chan todayStreamEvent) {
	h.mu.Lock()
	delete(h.subs, ch)
	h.mu.Unlock()
}

// serveStream answers one /stream request with server-sent events until the
// page goes away or the stream reaches its age limit.
func (h *todayStreamHub) serveStream(w http.ResponseWriter, r *http.Request, allowed func() bool) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "stream unsupported", http.StatusInternalServerError)
		return
	}
	var check <-chan time.Time
	if allowed != nil {
		if !allowed() {
			http.Error(w, "phone access ended", 403)
			return
		}
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		check = tick.C
	}
	ch := h.subscribe(r)
	defer h.unsubscribe(ch)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	fl.Flush()
	end := time.NewTimer(todayStreamMaxAge)
	defer end.Stop()
	// A stream with nothing to say for a long while ends and the page
	// reconnects, so no connection is held open forever.
	idle := time.NewTimer(25 * h.maxAge)
	defer idle.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-end.C:
			return
		case <-idle.C:
			return
		case <-check:
			if !allowed() {
				return
			}
		case ev := <-ch:
			if allowed != nil && !allowed() {
				return
			}
			idle.Reset(25 * h.maxAge)
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", bytes.TrimSpace(b)); err != nil {
				return
			}
			fl.Flush()
		}
	}
}
