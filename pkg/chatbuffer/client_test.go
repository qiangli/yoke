package chatbuffer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHub implements the Sprint 795 wire contract in memory.
type fakeHub struct {
	mu    sync.Mutex
	posts map[string][]Post // circle -> posts
	acked map[string]bool
	seq   int
}

func newFakeHub(t *testing.T) (*fakeHub, *httptest.Server) {
	t.Helper()
	h := &fakeHub{posts: map[string][]Post{}, acked: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/chat/circles/{circle}/posts", func(w http.ResponseWriter, r *http.Request) {
		circle := r.PathValue("circle")
		var p Post
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, `{"code":"bad","error":"bad body","fix":"bashy chat send NAME TEXT"}`, 400)
			return
		}
		if len(p.Body) > 8*1024 {
			w.WriteHeader(413)
			_, _ = w.Write([]byte(`{"code":"too-large","error":"body over 8 KiB","fix":"bashy chat send NAME TEXT with a shorter body"}`))
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, e := range h.posts[circle] {
			if e.ID == p.ID {
				w.WriteHeader(201)
				_ = json.NewEncoder(w).Encode(PostResult{ID: p.ID, ExpiresAt: e.ExpiresAt})
				return
			}
		}
		p.At = time.Now().UTC()
		p.ExpiresAt = p.At.Add(7 * 24 * time.Hour).Format(time.RFC3339)
		h.posts[circle] = append(h.posts[circle], p)
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(PostResult{ID: p.ID, ExpiresAt: p.ExpiresAt})
	})
	list := func(w http.ResponseWriter, r *http.Request) {
		circle := r.PathValue("circle")
		seat := r.URL.Query().Get("seat")
		after := r.URL.Query().Get("after")
		h.mu.Lock()
		defer h.mu.Unlock()
		var out []Post
		cursor := after
		for _, p := range h.posts[circle] {
			if h.acked[p.ID] {
				continue
			}
			for _, to := range p.To {
				if to == seat {
					out = append(out, p)
					break
				}
			}
		}
		if out == nil {
			out = []Post{}
		}
		h.seq++
		cursor = "cursor-" + strings.TrimPrefix(cursor, "cursor-")
		// Cursor encodes count delivered so far for this test: use last post id.
		if len(out) > 0 {
			cursor = out[len(out)-1].ID
		} else if after != "" {
			cursor = after
		}
		_ = json.NewEncoder(w).Encode(Result{Posts: out, Cursor: cursor})
	}
	mux.HandleFunc("GET /api/v1/chat/circles/{circle}/wait", list)
	mux.HandleFunc("GET /api/v1/chat/circles/{circle}/posts", list)
	mux.HandleFunc("POST /api/v1/chat/circles/{circle}/posts/{id}/ack", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.acked[r.PathValue("id")] = true
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return h, srv
}

func TestPostThenWaitDeliversOnceAndAckRemoves(t *testing.T) {
	hub, srv := newFakeHub(t)
	c := New(srv.URL, "test-token")
	ctx := context.Background()
	if _, err := c.Post(ctx, "circle1", Post{Room: "room1", ID: "p1", From: "alice@hostA", To: []string{"bob@hostB"}, Body: "hello"}); err != nil {
		t.Fatal(err)
	}
	// Idempotent repeat.
	if _, err := c.Post(ctx, "circle1", Post{Room: "room1", ID: "p1", From: "alice@hostA", To: []string{"bob@hostB"}, Body: "hello"}); err != nil {
		t.Fatal(err)
	}
	res, err := c.Wait(ctx, "circle1", "bob@hostB", "", 1)
	if err != nil || len(res.Posts) != 1 || res.Posts[0].Body != "hello" || res.Cursor == "" {
		t.Fatalf("wait: %+v err=%v", res, err)
	}
	if err := c.Ack(ctx, "circle1", "p1", "bob@hostB"); err != nil {
		t.Fatal(err)
	}
	res, err = c.Read(ctx, "circle1", "bob@hostB", res.Cursor)
	if err != nil || len(res.Posts) != 0 {
		t.Fatalf("after ack read: %+v err=%v acked=%v", res, err, hub.acked)
	}
}

func TestHubErrorCarriesFix(t *testing.T) {
	_, srv := newFakeHub(t)
	c := New(srv.URL, "tok")
	_, err := c.Post(context.Background(), "c1", Post{Room: "r", ID: "big", From: "a@h", To: []string{"b@h"}, Body: strings.Repeat("x", 9000)})
	if err == nil || !strings.Contains(err.Error(), "bashy chat send") {
		t.Fatalf("want fix in error, got %v", err)
	}
	var he *Error
	if !AsError(err, &he) || he.Fix == "" {
		t.Fatalf("want *Error with Fix, got %T %v", err, err)
	}
}

func TestPostEnvelopeRoundTripsThroughWait(t *testing.T) {
	_, srv := newFakeHub(t)
	c := New(srv.URL, "tok")
	ctx := context.Background()
	env := json.RawMessage(`{"id":"p-env","room_id":"room1","topic":"Topic A","roster":["alice@hostA","bob@hostB"],"from":"alice@hostA","to":"bob@hostB","kind":"message","body":"hello","at":"2026-01-01T00:00:00Z"}`)
	if _, err := c.Post(ctx, "circle1", Post{Room: "room1", ID: "p-env", From: "alice@hostA", To: []string{"bob@hostB"}, Body: "hello", Envelope: env}); err != nil {
		t.Fatal(err)
	}
	res, err := c.Wait(ctx, "circle1", "bob@hostB", "", 1)
	if err != nil || len(res.Posts) != 1 {
		t.Fatalf("wait: %+v err=%v", res, err)
	}
	if string(res.Posts[0].Envelope) != string(env) {
		t.Fatalf("envelope = %s, want %s", res.Posts[0].Envelope, env)
	}
}

func TestPostOversizeWholeRequestFailsWithFix(t *testing.T) {
	_, srv := newFakeHub(t)
	c := New(srv.URL, "tok")
	env := json.RawMessage(`{"id":"big","room_id":"r","body":"` + strings.Repeat("x", 9000) + `"}`)
	_, err := c.Post(context.Background(), "c1", Post{Room: "r", ID: "big", From: "a@h", To: []string{"b@h"}, Body: "hi", Envelope: env})
	if err == nil || !strings.Contains(err.Error(), "fix:") || !strings.Contains(err.Error(), "bashy") {
		t.Fatalf("oversize whole request must fail with cause and fix, got %v", err)
	}
	var he *Error
	if !AsError(err, &he) || he.Status != 413 {
		t.Fatalf("want 413 *Error, got %v", err)
	}
}

func TestNoBufferStatusesAreClassified(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{404, `{"code":"not-found","error":"no such route","fix":"bashy inbox"}`},
		{405, `{"code":"method-not-allowed","error":"not allowed","fix":"bashy inbox"}`},
		{501, `{"code":"not-implemented","error":"not implemented","fix":"bashy inbox"}`},
		{400, `{"code":"feature-absent","error":"chat buffer is not offered","fix":"bashy inbox"}`},
		{400, `{"code":"no_buffer","error":"chat buffer is not offered","fix":"bashy inbox"}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		c := New(srv.URL, "tok")
		_, err := c.Post(context.Background(), "c1", Post{Room: "r", ID: "p", From: "a@h", To: []string{"b@h"}, Body: "hi"})
		srv.Close()
		if err == nil || !IsNoBuffer(err) || IsUnreachable(err) {
			t.Fatalf("status %d: want no-buffer error, got %v", tc.status, err)
		}
	}
	// A real hub error (403) is not no-buffer.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`{"code":"forbidden","error":"not a member","fix":"bashy inbox"}`))
	}))
	defer srv.Close()
	_, err := New(srv.URL, "tok").Post(context.Background(), "c1", Post{Room: "r", ID: "p", From: "a@h", To: []string{"b@h"}, Body: "hi"})
	if err == nil || IsNoBuffer(err) {
		t.Fatalf("403 must not be no-buffer, got %v", err)
	}
}

func TestUnreachableIsClassified(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close() // hub down
	c := New(url, "tok")
	_, err := c.Post(context.Background(), "c1", Post{Room: "r", ID: "p", From: "a@h", To: []string{"b@h"}, Body: "hi"})
	if err == nil || !IsUnreachable(err) {
		t.Fatalf("want unreachable, got %v", err)
	}
	if !strings.Contains(err.Error(), "fix") && !strings.Contains(err.Error(), "bashy") {
		t.Fatalf("unreachable error must name a fix: %v", err)
	}
}
