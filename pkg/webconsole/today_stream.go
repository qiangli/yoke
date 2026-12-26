// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

// todayStreamMaxAge bounds one stream so a reconnect re-checks access.
const todayStreamMaxAge = 10 * time.Minute

// todayStreamEvent is one server-sent event: a full record, or only the
// status line when nothing but the live counts moved.
type todayStreamEvent struct {
	Type   string          `json:"type"`
	Record json.RawMessage `json:"record,omitempty"`
	Stats  string          `json:"stats,omitempty"`
}

// todayStreamHub shares one read of the feed record across every open page.
// It exists only while at least one page is listening. The shared read is
// made with a copy of a gated subscriber's own request (same mount, same
// sign-in, same headers), never with a synthesized bare request: every page
// behind this mount belongs to the one signed-in owner, and a relayed
// request never reaches the stream at all (see todayFrameHandler).
type todayStreamHub struct {
	next http.Handler

	// Timings are captured when the hub is made, so a test that shortens
	// the package timings and later restores them never races a reader
	// that is still running.
	tick        time.Duration
	maxAge      time.Duration
	readTimeout time.Duration

	mu       sync.Mutex
	subs     map[chan todayStreamEvent]struct{}
	running  bool
	reading  bool
	template *http.Request
	record   json.RawMessage
	canon    string
	stats    string
	fetched  time.Time
	haveGood bool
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

func (h *todayStreamHub) readRecord() ([]byte, bool) {
	h.mu.Lock()
	tpl := h.template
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
	h.next.ServeHTTP(rec, req)
	if rec.code != http.StatusOK {
		return nil, false
	}
	return rec.body.Bytes(), true
}

// refresh reads once when the cache has aged out and broadcasts what changed.
// A failed read keeps the last good record and says nothing.
func (h *todayStreamHub) refresh() {
	h.mu.Lock()
	if h.reading {
		h.mu.Unlock()
		return
	}
	if h.haveGood && time.Since(h.fetched) < h.maxAge {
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
	if !ok {
		return
	}
	canon, stats, ok := todayRecordParts(raw)
	if !ok {
		return
	}

	h.mu.Lock()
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
		n := len(h.subs)
		h.mu.Unlock()
		if n == 0 {
			h.mu.Lock()
			h.running = false
			h.mu.Unlock()
			return
		}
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
	rec, stats, have := h.record, h.stats, h.haveGood
	h.mu.Unlock()
	if start {
		go h.run()
	}
	if have {
		ch <- todayStreamEvent{Type: "record", Record: rec, Stats: stats}
	} else {
		go h.refresh()
	}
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
