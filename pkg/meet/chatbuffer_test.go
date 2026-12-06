package meet

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
)

// fakeBufferHub is a minimal in-memory hub for meet-level tests.
type fakeBufferHub struct {
	mu    sync.Mutex
	posts []chatbuffer.Post
	acked map[string]bool
}

func startFakeBuffer(t *testing.T) (*fakeBufferHub, *chatbuffer.Client) {
	t.Helper()
	h := &fakeBufferHub{acked: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/chat/circles/{circle}/posts", func(w http.ResponseWriter, r *http.Request) {
		var p chatbuffer.Post
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			w.WriteHeader(400)
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, e := range h.posts {
			if e.ID == p.ID {
				w.WriteHeader(201)
				_ = json.NewEncoder(w).Encode(chatbuffer.PostResult{ID: p.ID, ExpiresAt: e.ExpiresAt})
				return
			}
		}
		p.At = time.Now().UTC()
		p.ExpiresAt = p.At.Add(24 * time.Hour).Format(time.RFC3339)
		h.posts = append(h.posts, p)
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(chatbuffer.PostResult{ID: p.ID, ExpiresAt: p.ExpiresAt})
	})
	list := func(w http.ResponseWriter, r *http.Request) {
		seat := r.URL.Query().Get("seat")
		after := r.URL.Query().Get("after")
		h.mu.Lock()
		defer h.mu.Unlock()
		out := []chatbuffer.Post{}
		cursor := after
		seenAfter := after == ""
		for _, p := range h.posts {
			if !seenAfter {
				if p.ID == after {
					seenAfter = true
				}
				continue
			}
			if h.acked[p.ID] {
				continue
			}
			for _, to := range p.To {
				if to == seat {
					out = append(out, p)
					cursor = p.ID
					break
				}
			}
		}
		_ = json.NewEncoder(w).Encode(chatbuffer.Result{Posts: out, Cursor: cursor})
	}
	mux.HandleFunc("GET /api/v1/chat/circles/{circle}/wait", list)
	mux.HandleFunc("GET /api/v1/chat/circles/{circle}/posts", list)
	mux.HandleFunc("POST /api/v1/chat/circles/{circle}/posts/{id}/ack", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.acked[r.PathValue("id")] = true
		_, _ = w.Write([]byte(`{}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return h, chatbuffer.New(srv.URL, "tok")
}

func useBuffer(t *testing.T, c *chatbuffer.Client) {
	t.Helper()
	prev := bufferClientFn
	bufferClientFn = func(context.Context) (*chatbuffer.Client, error) { return c, nil }
	t.Cleanup(func() { bufferClientFn = prev })
}

func TestBufferSendHubDownOwnerFallsBackMemberFails(t *testing.T) {
	// Hub down: closed server.
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	useBuffer(t, chatbuffer.New(deadURL, "tok"))

	// Owner fallback writes directly to a bare git store.
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "Fixture")
	t.Setenv("GIT_AUTHOR_EMAIL", "fixture@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Fixture")
	t.Setenv("GIT_COMMITTER_EMAIL", "fixture@example.invalid")
	store := filepath.Join(t.TempDir(), "room.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=discussion", store).CombinedOutput(); err != nil {
		t.Fatalf("init bare store: %v %s", err, out)
	}
	ownerMsg := SharedEvent{ID: "own1", RoomID: "room-owner", Circle: "owner", From: "alice@hostA", Roster: []string{"alice@hostA", "bob@hostB"}, Body: "hi", ownsStorage: true}
	if err := putSharedStorage(context.Background(), store, ownerMsg); err != nil {
		t.Fatalf("owner hub-down send should fall back to the direct store write: %v", err)
	}
	out, err := exec.Command("git", "-C", store, "ls-tree", "-r", "--name-only", "HEAD").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "rooms/room-owner/msg/own1.json") {
		t.Fatalf("owner fallback store files = %q err=%v", out, err)
	}

	memberMsg := SharedEvent{ID: "mem1", RoomID: "room-member", Circle: "team", From: "carol@hostC", Roster: []string{"carol@hostC", "bob@hostB"}, Body: "hi"}
	err = putSharedStorage(context.Background(), store, memberMsg)
	if err == nil || !strings.Contains(err.Error(), "hub-unreachable") || !strings.Contains(err.Error(), "bashy") {
		t.Fatalf("member hub-down send must fail loudly with cause and fix, got %v", err)
	}
}

func TestBufferIntakeDeliversOnceAcksAndCursorSurvivesRestart(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	fleettest.Ring(t)
	hub, client := startFakeBuffer(t)
	useBuffer(t, client)
	ctx := context.Background()
	if _, err := client.Post(ctx, "team", chatbuffer.Post{Room: "buf-room-1", ID: "post-1", From: "alice@hostA", To: []string{"bob@hostB"}, Body: "hello via buffer"}); err != nil {
		t.Fatal(err)
	}
	n, err := DeliverFromBuffer(ctx, "team", "bob@hostB")
	if err != nil || n != 1 {
		t.Fatalf("first intake: n=%d err=%v", n, err)
	}
	events, err := readRoomTranscript("buf-room-1")
	if err != nil || len(events) != 1 || events[0].Text != "hello via buffer" {
		t.Fatalf("transcript: %+v err=%v", events, err)
	}
	hub.mu.Lock()
	acked := hub.acked["post-1"]
	hub.mu.Unlock()
	if !acked {
		t.Fatal("intake must ack after filing")
	}
	// Cursor persisted: a second pass (simulated restart — state is only on
	// disk) delivers nothing again.
	n, err = DeliverFromBuffer(ctx, "team", "bob@hostB")
	if err != nil || n != 0 {
		t.Fatalf("second intake: n=%d err=%v", n, err)
	}
	if events, _ = readRoomTranscript("buf-room-1"); len(events) != 1 {
		t.Fatalf("duplicate filed after restart: %d events", len(events))
	}
	cur, err := loadBufferCursor("team", "bob@hostB")
	if err != nil || cur != "post-1" {
		t.Fatalf("persisted cursor = %q err=%v, want post-1", cur, err)
	}
}
