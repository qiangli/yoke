package meet

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/feed"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
)

// fakeBufferHub is a minimal in-memory hub for meet-level tests.
type fakeBufferHub struct {
	mu    sync.Mutex
	posts map[string][]chatbuffer.Post // circle -> posts
	acked map[string]bool
}

func (h *fakeBufferHub) allPosts() []chatbuffer.Post {
	var out []chatbuffer.Post
	for _, ps := range h.posts {
		out = append(out, ps...)
	}
	return out
}

func startFakeBuffer(t *testing.T) (*fakeBufferHub, *chatbuffer.Client) {
	t.Helper()
	h := &fakeBufferHub{posts: map[string][]chatbuffer.Post{}, acked: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/chat/circles/{circle}/posts", func(w http.ResponseWriter, r *http.Request) {
		circle := r.PathValue("circle")
		var p chatbuffer.Post
		// Like the hub, refuse fields outside the post contract.
		var wire struct {
			Room     string          `json:"room"`
			ID       string          `json:"id"`
			From     string          `json:"from"`
			To       []string        `json:"to"`
			Body     string          `json:"body"`
			Envelope json.RawMessage `json:"envelope"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&wire); err == nil {
			p = chatbuffer.Post{Room: wire.Room, ID: wire.ID, From: wire.From, To: wire.To, Body: wire.Body, Envelope: wire.Envelope}
		} else {
			w.WriteHeader(400)
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, e := range h.posts[circle] {
			if e.ID == p.ID {
				w.WriteHeader(201)
				_ = json.NewEncoder(w).Encode(chatbuffer.PostResult{ID: p.ID, ExpiresAt: e.ExpiresAt})
				return
			}
		}
		p.At = time.Now().UTC()
		p.ExpiresAt = p.At.Add(7 * 24 * time.Hour).Format(time.RFC3339)
		h.posts[circle] = append(h.posts[circle], p)
		w.WriteHeader(201)
		_ = json.NewEncoder(w).Encode(chatbuffer.PostResult{ID: p.ID, ExpiresAt: p.ExpiresAt})
	})
	list := func(w http.ResponseWriter, r *http.Request) {
		circle := r.PathValue("circle")
		seat := r.URL.Query().Get("seat")
		after := r.URL.Query().Get("after")
		h.mu.Lock()
		defer h.mu.Unlock()
		out := []chatbuffer.Post{}
		cursor := after
		seenAfter := after == ""
		for _, p := range h.posts[circle] {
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

func TestNoBufferHubFallsBackToDirectStoreForEverySeatAndProbesOnce(t *testing.T) {
	var probes int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probes++
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"code":"not-found","error":"chat buffer is not offered","fix":"bashy inbox"}`))
	}))
	t.Cleanup(srv.Close)
	clearBufferAbsenceForTest()
	useBuffer(t, chatbuffer.New(srv.URL, "tok"))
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
	ctx := context.Background()
	// Member and owner seats both keep the previous direct-store behaviour.
	for _, msg := range []SharedEvent{
		{ID: "nb-mem", RoomID: "room-nb-member", Circle: "team", From: "carol@hostC", Roster: []string{"carol@hostC", "bob@hostB"}, Body: "member hi"},
		{ID: "nb-own", RoomID: "room-nb-owner", Circle: "owner", From: "alice@hostA", Roster: []string{"alice@hostA", "bob@hostB"}, Body: "owner hi", ownsStorage: true},
		{ID: "nb-mem2", RoomID: "room-nb-member", Circle: "team", From: "carol@hostC", Roster: []string{"carol@hostC", "bob@hostB"}, Body: "member again"},
	} {
		if err := putSharedStorage(ctx, store, msg); err != nil {
			t.Fatalf("no-buffer send %s must fall back to the direct store: %v", msg.ID, err)
		}
	}
	out, err := exec.Command("git", "-C", store, "ls-tree", "-r", "--name-only", "HEAD").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "rooms/room-nb-member/msg/nb-mem.json") || !strings.Contains(string(out), "rooms/room-nb-owner/msg/nb-own.json") {
		t.Fatalf("no-buffer store files = %q err=%v", out, err)
	}
	if probes != 1 {
		t.Fatalf("buffer probes = %d, want 1 (absence remembered for a short while)", probes)
	}
	// Buffer intake on a no-buffer hub is a silent no-op.
	if n, err := DeliverFromBuffer(ctx, "team", "bob@hostB"); err != nil || n != 0 {
		t.Fatalf("no-buffer intake: n=%d err=%v", n, err)
	}
	if probes != 1 {
		t.Fatalf("buffer probes after intake = %d, want 1", probes)
	}
}

func clearBufferAbsenceForTest() {
	bufferAbsenceMu.Lock()
	defer bufferAbsenceMu.Unlock()
	bufferAbsence = map[string]time.Time{}
}

func TestGitIntakeFullEnvelopeWithoutTopicOrRosterKeepsExistingAdmission(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "Fixture")
	t.Setenv("GIT_AUTHOR_EMAIL", "fixture@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Fixture")
	t.Setenv("GIT_COMMITTER_EMAIL", "fixture@example.invalid")
	fleettest.Ring(t)
	store := filepath.Join(t.TempDir(), "room.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=discussion", store).CombinedOutput(); err != nil {
		t.Fatalf("init bare store: %v %s", err, out)
	}
	prev := SharedStorageAddresses
	SharedStorageAddresses = func() []string { return []string{store} }
	t.Cleanup(func() { SharedStorageAddresses = prev })
	useBuffer(t, nil)
	// A full SharedEvent marshalled by a peer (topic/roster keys present,
	// values empty) is not a hub minimal envelope: existing admission
	// (sender-not-seated) applies, not the minimal-envelope hold.
	full, _ := json.Marshal(SharedEvent{ID: "full-1", RoomID: "git-room-full", From: "alice@hostA", Body: "full hello"})
	if err := feed.PutStoreFile(context.Background(), store, "rooms/git-room-full/msg/full-1.json", full); err != nil {
		t.Fatal(err)
	}
	_, err := DeliverSharedStorage(context.Background())
	if err == nil || strings.Contains(err.Error(), "minimal-envelope-held") || !strings.Contains(err.Error(), "sender-not-seated") {
		t.Fatalf("full envelope must keep existing admission, got %v", err)
	}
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

func TestPostToBufferSendsFullEnvelope(t *testing.T) {
	hub, client := startFakeBuffer(t)
	useBuffer(t, client)
	msg := SharedEvent{ID: "env-1", RoomID: "buf-room-env", Circle: "team", Topic: "Envelope topic",
		Roster: []string{"alice@hostA", "bob@hostB"}, From: "alice@hostA", To: "bob@hostB", Kind: "message", Body: "hello envelope", At: time.Now().UTC()}
	attempted, err := postToBuffer(context.Background(), msg)
	if !attempted || err != nil {
		t.Fatalf("postToBuffer: attempted=%v err=%v", attempted, err)
	}
	hub.mu.Lock()
	posts := hub.allPosts()
	hub.mu.Unlock()
	if len(posts) != 1 || len(posts[0].Envelope) == 0 {
		t.Fatalf("hub posts = %+v, want one with envelope", posts)
	}
	var env SharedEvent
	if err := json.Unmarshal(posts[0].Envelope, &env); err != nil {
		t.Fatal(err)
	}
	if env.Topic != "Envelope topic" || len(env.Roster) != 2 || env.Body != "hello envelope" || posts[0].Body != "hello envelope" {
		t.Fatalf("envelope = %+v post=%+v", env, posts[0])
	}
}

func TestPostToBufferOversizeEnvelopeFailsWithFix(t *testing.T) {
	_, client := startFakeBuffer(t)
	useBuffer(t, client)
	msg := SharedEvent{ID: "env-big", RoomID: "buf-room-big", Circle: "team", Topic: strings.Repeat("t", 9000),
		Roster: []string{"alice@hostA", "bob@hostB"}, From: "alice@hostA", To: "bob@hostB", Kind: "message", Body: "hi"}
	_, err := postToBuffer(context.Background(), msg)
	if err == nil || !strings.Contains(err.Error(), "fix:") || chatbuffer.IsUnreachable(err) {
		t.Fatalf("oversize envelope must fail loudly (not unreachable) with fix, got %v", err)
	}
}

func TestBufferEnvelopeIntakeOpensMirrorWithTopicAndRoster(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	fleettest.Ring(t)
	_, client := startFakeBuffer(t)
	useBuffer(t, client)
	ctx := context.Background()
	envEvent := SharedEvent{ID: "env-post-1", RoomID: "buf-room-topic", Circle: "team", Topic: "Mirror topic",
		Roster: []string{"alice@hostA", "bob@hostB"}, From: "alice@hostA", To: "bob@hostB", Kind: "message", Body: "first post", At: time.Now().UTC()}
	raw, _ := json.Marshal(envEvent)
	if _, err := client.Post(ctx, "team", chatbuffer.Post{Room: "buf-room-topic", ID: "env-post-1", From: "alice@hostA", To: []string{"bob@hostB"}, Body: "first post", Envelope: raw}); err != nil {
		t.Fatal(err)
	}
	n, err := DeliverFromBuffer(ctx, "team", "bob@hostB")
	if err != nil || n != 1 {
		t.Fatalf("intake: n=%d err=%v", n, err)
	}
	st, err := loadState("buf-room-topic")
	if err != nil || st.Topic != "Mirror topic" {
		t.Fatalf("mirror state = %+v err=%v, want topic from envelope", st, err)
	}
	if events, _ := readRoomTranscript("buf-room-topic"); len(events) != 1 || events[0].Text != "first post" {
		t.Fatalf("transcript = %+v", events)
	}
	// Dedupe by id on redelivery path is covered by cursor; envelope roster seated alice.
	if !containsFold(sharedRoster(st, storageHost()), "alice@hostA") && !containsFold(st.attendees(), "alice@hostA") {
		t.Fatalf("mirror roster does not seat sender: participants=%v observers=%v attendees=%v", st.Participants, st.Observers, st.attendees())
	}
}

func TestBufferNoEnvelopeHeldForUnknownRoomAndAcceptedForKnownRoom(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	fleettest.Ring(t)
	hub, client := startFakeBuffer(t)
	useBuffer(t, client)
	ctx := context.Background()
	// Unknown room, no envelope: held, not acked, no mirror.
	if _, err := client.Post(ctx, "team", chatbuffer.Post{Room: "buf-room-unknown", ID: "noenv-1", From: "alice@hostA", To: []string{"bob@hostB"}, Body: "held post"}); err != nil {
		t.Fatal(err)
	}
	n, err := DeliverFromBuffer(ctx, "team", "bob@hostB")
	if err == nil || !IsBufferHeld(err) || !strings.Contains(err.Error(), "fix:") || n != 0 {
		t.Fatalf("unknown no-envelope post must be held with cause and fix: n=%d err=%v", n, err)
	}
	hub.mu.Lock()
	acked := hub.acked["noenv-1"]
	hub.mu.Unlock()
	if acked {
		t.Fatal("held post must not be acked")
	}
	if _, err := loadState("buf-room-unknown"); err == nil {
		t.Fatal("held post must not open a mirror")
	}
	// Open the room via an envelope post in a fresh circle.
	envEvent := SharedEvent{ID: "open-1", RoomID: "buf-room-known", Circle: "teamB", Topic: "Known topic",
		Roster: []string{"alice@hostA", "bob@hostB"}, From: "alice@hostA", To: "bob@hostB", Kind: "message", Body: "opener", At: time.Now().UTC()}
	raw, _ := json.Marshal(envEvent)
	if _, err := client.Post(ctx, "teamB", chatbuffer.Post{Room: "buf-room-known", ID: "open-1", From: "alice@hostA", To: []string{"bob@hostB"}, Body: "opener", Envelope: raw}); err != nil {
		t.Fatal(err)
	}
	if n, err := DeliverFromBuffer(ctx, "teamB", "bob@hostB"); err != nil || n != 1 {
		t.Fatalf("opener intake: n=%d err=%v", n, err)
	}
	// A no-envelope post from a roster sender to the known room is accepted.
	if _, err := client.Post(ctx, "teamC", chatbuffer.Post{Room: "buf-room-known", ID: "noenv-2", From: "alice@hostA", To: []string{"bob@hostB"}, Body: "second post"}); err != nil {
		t.Fatal(err)
	}
	n2, err2 := DeliverFromBuffer(ctx, "teamC", "bob@hostB")
	if err2 != nil || n2 != 1 {
		t.Fatalf("known-room no-envelope intake: n=%d err=%v", n2, err2)
	}
	if events, _ := readRoomTranscript("buf-room-known"); len(events) != 2 {
		t.Fatalf("known room transcript = %+v, want opener + second post", events)
	}
	// A no-envelope post from a non-roster sender to the known room is held.
	if _, err := client.Post(ctx, "teamD", chatbuffer.Post{Room: "buf-room-known", ID: "noenv-9", From: "mallory@hostX", To: []string{"bob@hostB"}, Body: "intruder"}); err != nil {
		t.Fatal(err)
	}
	if _, err := DeliverFromBuffer(ctx, "teamD", "bob@hostB"); err == nil || !IsBufferHeld(err) {
		t.Fatalf("non-roster no-envelope post must be held, got %v", err)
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
	env1, _ := json.Marshal(SharedEvent{ID: "post-1", RoomID: "buf-room-1", Circle: "team", Topic: "Buffer room",
		Roster: []string{"alice@hostA", "bob@hostB"}, From: "alice@hostA", To: "bob@hostB", Kind: "message", Body: "hello via buffer", At: time.Now().UTC()})
	if _, err := client.Post(ctx, "team", chatbuffer.Post{Room: "buf-room-1", ID: "post-1", From: "alice@hostA", To: []string{"bob@hostB"}, Body: "hello via buffer", Envelope: env1}); err != nil {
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

func TestGitIntakeAcceptsMinimalEnvelopeForKnownRoomAndHoldsUnknown(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "Fixture")
	t.Setenv("GIT_AUTHOR_EMAIL", "fixture@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Fixture")
	t.Setenv("GIT_COMMITTER_EMAIL", "fixture@example.invalid")
	fleettest.Ring(t)
	store := filepath.Join(t.TempDir(), "room.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=discussion", store).CombinedOutput(); err != nil {
		t.Fatalf("init bare store: %v %s", err, out)
	}
	// Known room whose roster seats alice@hostA.
	st := &State{ID: "git-room-known", Topic: "Git known topic", Participants: []string{"alice@hostA", "bob@hostB"},
		Board: true, Shared: true, Storage: store, Status: "open", Cwd: t.TempDir(), Created: time.Now().UTC()}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	prev := SharedStorageAddresses
	SharedStorageAddresses = func() []string { return []string{store} }
	t.Cleanup(func() { SharedStorageAddresses = prev })
	// No hub client: buffer intake is a no-op in this test.
	useBuffer(t, nil)
	ctx := context.Background()
	// Minimal envelope (hub-originated shape, to as array) for the known room.
	minimal := `{"id":"min-1","room_id":"git-room-known","from":"alice@hostA","to":["bob@hostB"],"kind":"message","body":"minimal hello","at":"2026-01-01T00:00:00Z"}`
	if err := feed.PutStoreFile(ctx, store, "rooms/git-room-known/msg/min-1.json", []byte(minimal)); err != nil {
		t.Fatal(err)
	}
	// Minimal envelope for an unknown room must be held, not filed as a mirror.
	minimalUnknown := `{"id":"min-2","room_id":"git-room-unknown","from":"alice@hostA","to":["bob@hostB"],"kind":"message","body":"unknown hello","at":"2026-01-01T00:00:00Z"}`
	if err := feed.PutStoreFile(ctx, store, "rooms/git-room-unknown/msg/min-2.json", []byte(minimalUnknown)); err != nil {
		t.Fatal(err)
	}
	intake, err := DeliverSharedStorage(ctx)
	if intake.Delivered != 1 {
		t.Fatalf("intake = %+v err=%v, want exactly the known-room minimal post delivered", intake, err)
	}
	// Since b1dd3c07 a hold is recorded on the intake, not returned as an
	// error (a held post must not make a successful read fail).
	if err != nil || len(intake.Held) != 1 || !strings.Contains(intake.Held[0], "held") || !strings.Contains(intake.Held[0], "fix: ") || !strings.Contains(intake.Held[0], "bashy meet show git-room-unknown") {
		t.Fatalf("unknown minimal post must be held with cause and fix, got held=%q err=%v", intake.Held, err)
	}
	if events, _ := readRoomTranscript("git-room-known"); len(events) != 1 || events[0].Text != "minimal hello" {
		t.Fatalf("known room transcript = %+v", events)
	}
	if _, err := loadState("git-room-unknown"); err == nil {
		t.Fatal("unknown minimal post must not open a mirror")
	}
	// Second pass: known post deduped by cursor/dedupe, unknown stays held.
	intake, _ = DeliverSharedStorage(ctx)
	if intake.Delivered != 0 {
		t.Fatalf("second intake delivered %d, want 0", intake.Delivered)
	}
}

func TestBufferIntakeWholeRoomStaysWholeRoom(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	fleettest.Ring(t)
	hub, client := startFakeBuffer(t)
	useBuffer(t, client)
	ctx := context.Background()
	const me, x = "human@u1", "adaagent@hostA"
	four := []string{x, "bert@hostB", "bertagent@hostB"}
	two := []string{x}
	rooms := map[string][]string{"buf-four": four, "buf-two": two}
	for id, participants := range rooms {
		st := &State{ID: id, Topic: id, Circle: "teamE", Human: me, Participants: participants,
			Board: true, Shared: true, Status: "open", Cwd: t.TempDir(), Created: time.Now().UTC()}
		if err := st.save(); err != nil {
			t.Fatal(err)
		}
	}
	// A bashy sender marks the envelope; its roster is the room's.
	envelope := func(room string, marked bool) json.RawMessage {
		raw, err := json.Marshal(SharedEvent{RoomID: room, From: me, Roster: append([]string{me}, rooms[room]...), ToAll: marked})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	cases := []struct {
		name, room, want string
		to               []string
		toAll            bool
		envelope         json.RawMessage
	}{
		{name: "marked page, four seats", room: "buf-four", to: append([]string{me}, four...), toAll: true},
		{name: "marked page, browser knows one", room: "buf-four", to: []string{x, me}, toAll: true},
		{name: "marked page, two seats", room: "buf-two", to: []string{x, me}, toAll: true},
		{name: "marked page, one recipient", room: "buf-two", to: []string{x}, toAll: true},
		{name: "typed direct", room: "buf-four", to: []string{x}, want: x},
		{name: "typed direct, two seats", room: "buf-two", to: []string{x}, want: x},
		{name: "old page, four seats", room: "buf-four", to: []string{x, me}},
		{name: "old page, two seats", room: "buf-two", to: []string{x, me}, want: x},
		{name: "marked bashy, one other", room: "buf-two", to: []string{x}, envelope: envelope("buf-two", true)},
		{name: "old bashy, one other", room: "buf-two", to: []string{x}, envelope: envelope("buf-two", false), want: x},
		{name: "unmarked envelope echo, four seats", room: "buf-four", to: []string{x, me}, envelope: envelope("buf-four", false)},
	}
	for i, c := range cases {
		// Filed as the buffer holds it: only the server sets the wire mark.
		now := time.Now().UTC()
		hub.mu.Lock()
		hub.posts["teamE"] = append(hub.posts["teamE"], chatbuffer.Post{Room: c.room, ID: fmt.Sprintf("p-%d", i), From: me,
			To: c.to, ToAll: c.toAll, Body: c.name, Envelope: c.envelope, At: now, ExpiresAt: now.Add(time.Hour).Format(time.RFC3339)})
		hub.mu.Unlock()
	}
	if n, err := DeliverFromBuffer(ctx, "teamE", x); err != nil || n != len(cases) {
		t.Fatalf("intake: n=%d err=%v", n, err)
	}
	got := map[string]string{}
	for room := range rooms {
		events, err := readRoomTranscript(room)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range events {
			got[ev.Text] = ev.To
		}
	}
	for _, c := range cases {
		if to, ok := got[c.name]; !ok || to != c.want {
			t.Errorf("%s: To = %q (filed %v), want %q", c.name, to, ok, c.want)
		}
	}
}

// A bashy sender says "to the whole room" in the envelope only and adds no
// field to the post itself. "all" is not a seat.
func TestBufferPostMarksWholeRoomInEnvelope(t *testing.T) {
	fake, client := startFakeBuffer(t)
	useBuffer(t, client)
	roster := []string{"ada@host-ada", "bert@host-bert", "bertagent@host-bert"}
	for _, c := range []struct {
		to   string
		all  bool
		want []string
	}{
		{"", true, roster[1:]},
		{AllSeats, true, roster[1:]},
		{roster[1], false, roster[1:2]},
	} {
		msg := SharedEvent{ID: "mark-" + c.to, RoomID: "r", Circle: "teamE", From: roster[0], To: c.to, Roster: roster, Body: "hi"}
		if attempted, err := postToBuffer(context.Background(), msg); !attempted || err != nil {
			t.Fatalf("to %q: attempted=%v err=%v", c.to, attempted, err)
		}
		fake.mu.Lock()
		posts := fake.posts["teamE"]
		p := posts[len(posts)-1]
		fake.mu.Unlock()
		var env SharedEvent
		if err := json.Unmarshal(p.Envelope, &env); err != nil {
			t.Fatal(err)
		}
		if env.ToAll != c.all || p.ToAll || strings.Join(p.To, ",") != strings.Join(c.want, ",") {
			t.Errorf("to %q: envelope mark=%v wire mark=%v recipients=%v", c.to, env.ToAll, p.ToAll, p.To)
		}
	}
}

func TestBufferRecipientsDeduplicatesRoster(t *testing.T) {
	got := bufferRecipients(SharedEvent{
		From:   "adaagent@host-ada",
		Roster: []string{"ada@host-ada", "bert@host-bert", "adaagent@host-ada", "ada@host-ada"},
	})
	want := []string{"ada@host-ada", "bert@host-bert"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("bufferRecipients = %v, want %v", got, want)
	}
}
