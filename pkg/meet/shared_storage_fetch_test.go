package meet

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/feed"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
)

func useStoreVisitor(t *testing.T, visit func(ctx context.Context, address, prefix string, maxBytes int, freshFor time.Duration, file func(string, []byte) error) error) {
	t.Helper()
	prev := visitStoreFiles
	visitStoreFiles = visit
	t.Cleanup(func() { visitStoreFiles = prev })
}

// Stores fetched together each started a credential helper, and each helper a
// password window. They are visited one after another, and failures are still
// reported in store order.
func TestSharedStoresFetchOneAfterAnother(t *testing.T) {
	fetchStoresEveryPass(t)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	fleettest.Ring(t)
	useBuffer(t, nil)
	stores := []string{"store-c", "store-a", "store-b"}
	prev := SharedStorageAddresses
	SharedStorageAddresses = func() []string { return stores }
	t.Cleanup(func() { SharedStorageAddresses = prev })

	const fetch = 50 * time.Millisecond
	var visited, inVisit atomic.Int32
	useStoreVisitor(t, func(ctx context.Context, address, prefix string, maxBytes int, freshFor time.Duration, file func(string, []byte) error) error {
		if inVisit.Add(1) != 1 {
			t.Error("two stores visited at the same time")
		}
		defer inVisit.Add(-1)
		time.Sleep(fetch)
		visited.Add(1)
		if err := file("rooms/r1/meta.json", nil); err != nil {
			return err
		}
		if address == "store-b" {
			return nil
		}
		return errors.New("fetch failed for " + address)
	})

	_, err := DeliverSharedStorage(context.Background())
	if visited.Load() != 3 {
		t.Fatalf("visited %d stores, want 3", visited.Load())
	}
	if err == nil {
		t.Fatal("want the two store failures reported")
	}
	msg := err.Error()
	a, c := strings.Index(msg, "store-a"), strings.Index(msg, "store-c")
	if a < 0 || c < 0 || a > c || strings.Contains(msg, "fetch failed for store-b") {
		t.Fatalf("failures must name store-a then store-c only, got %v", err)
	}
}

// Passes may overlap, but their posts are filed one at a time.
func TestSharedStoreFilingIsSerial(t *testing.T) {
	fetchStoresEveryPass(t)
	useStoreVisitor(t, func(ctx context.Context, address, prefix string, maxBytes int, freshFor time.Duration, file func(string, []byte) error) error {
		for i := 0; i < 20; i++ {
			if err := file("rooms/r1/msg/x.json", nil); err != nil {
				return err
			}
		}
		return nil
	})
	var fileMu sync.Mutex
	var inFlight, most atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = visitSharedStore(context.Background(), "store", StoreFetchWindow, &fileMu, func(string, []byte) error {
				n := inFlight.Add(1)
				for {
					m := most.Load()
					if n <= m || most.CompareAndSwap(m, n) {
						break
					}
				}
				time.Sleep(time.Millisecond)
				inFlight.Add(-1)
				return nil
			})
		}()
	}
	wg.Wait()
	if most.Load() != 1 {
		t.Fatalf("%d posts were filed at once, want 1", most.Load())
	}
}

// Several stores that are not in sync make one line, and no failure.
func TestStoresNotInSyncAreOneLine(t *testing.T) {
	fetchStoresEveryPass(t)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	fleettest.Ring(t)
	useBuffer(t, nil)
	prev := SharedStorageAddresses
	SharedStorageAddresses = nil
	t.Cleanup(func() { SharedStorageAddresses = prev })
	for _, id := range []string{"a", "b"} {
		st := &State{ID: "room-" + id, Topic: id, Shared: true, Board: true, Storage: "store-" + id, Status: "open", Cwd: t.TempDir(), Created: time.Now().UTC()}
		if err := st.save(); err != nil {
			t.Fatal(err)
		}
	}
	useStoreVisitor(t, func(_ context.Context, address, _ string, _ int, _ time.Duration, _ func(string, []byte) error) error {
		return &feed.NotSyncedError{Remote: address}
	})
	intake, err := DeliverSharedStorage(context.Background())
	if err != nil {
		t.Fatalf("a saved copy is not a failure: %v", err)
	}
	var lines []string
	for _, held := range intake.Held {
		if strings.HasPrefix(held, StoreNotSynced) {
			lines = append(lines, held)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "store-a") || !strings.Contains(lines[0], "(and 1 more)") ||
		!strings.Contains(lines[0], "last good fetch never") {
		t.Fatalf("held = %q", intake.Held)
	}
}

// fetchStoresEveryPass turns the freshness window off for a test that
// writes a store and reads it back within the same second.
func fetchStoresEveryPass(t *testing.T) {
	t.Helper()
	prev := StoreFetchWindow
	StoreFetchWindow = 0
	t.Cleanup(func() { StoreFetchWindow = prev })
}

// The intake pass hands the store its fetch window when posts can arrive
// through a working hub buffer.
func TestIntakePassesTheFetchWindow(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	useBuffer(t, chatbuffer.New("http://hub.invalid", "token"))
	markBufferRead("http://hub.invalid")
	var got time.Duration
	useStoreVisitor(t, func(ctx context.Context, address, prefix string, maxBytes int, freshFor time.Duration, file func(string, []byte) error) error {
		got = freshFor
		return nil
	})
	var fileMu sync.Mutex
	if err := visitSharedStore(context.Background(), "store", storeFetchWindow(context.Background()), &fileMu, func(string, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got != StoreFetchWindow || got <= 0 || got >= time.Minute {
		t.Fatalf("fetch window = %v; want StoreFetchWindow, under the one-minute pickup cadence", got)
	}
}

// Regression (Sprint 832, 6ff6d72c): the window needs positive evidence
// that posts reach this host through the hub buffer. With no hub
// credential, a hub without a buffer, or a failed buffer read, a post may
// live only in the stores, so a read must fetch; a post just sent by
// another owner is otherwise hidden for up to the window (circle-chat e2e
// direct_chat_once_and_reply: "expected B's inbox to contain ... got 0").
// The evidence is on disk: each CLI call is a new process.
func TestStoreFetchWindowNeedsARecentBufferRead(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	clearBufferAbsenceForTest()
	t.Cleanup(clearBufferAbsenceForTest)
	const hub = "http://hub.invalid"
	useBuffer(t, nil)
	markBufferRead(hub)
	if w := storeFetchWindow(context.Background()); w != 0 {
		t.Fatalf("no hub credential: window = %v, want 0", w)
	}
	useBuffer(t, chatbuffer.New(hub, "token"))
	markBufferUnread(hub)
	if w := storeFetchWindow(context.Background()); w != 0 {
		t.Fatalf("buffer never read on this host: window = %v, want 0", w)
	}
	markBufferRead(hub)
	if w := storeFetchWindow(context.Background()); w != StoreFetchWindow {
		t.Fatalf("buffer read just now: window = %v, want %v", w, StoreFetchWindow)
	}
	old := time.Now().Add(-bufferReadTTL - time.Second)
	if err := os.Chtimes(bufferReadFile(hub), old, old); err != nil {
		t.Fatal(err)
	}
	if w := storeFetchWindow(context.Background()); w != 0 {
		t.Fatalf("buffer last read %v ago: window = %v, want 0", bufferReadTTL, w)
	}
	markBufferRead(hub)
	rememberBufferAbsent(hub)
	if w := storeFetchWindow(context.Background()); w != 0 {
		t.Fatalf("hub without a buffer: window = %v, want 0", w)
	}
}

// S885.1 (3): the stamp lives under the watched meet store. Rewriting it on
// every read woke the inbox relay's next full read, so an idle steward read
// its inbox back to back. A fresh stamp is left alone; a stale one is renewed.
func TestMarkBufferReadLeavesAFreshStampAlone(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	const hub = "http://hub.invalid"
	markBufferRead(hub)
	path := bufferReadFile(hub)
	fresh := time.Now().Add(-time.Second).Truncate(time.Second)
	if err := os.Chtimes(path, fresh, fresh); err != nil {
		t.Fatal(err)
	}
	markBufferRead(hub)
	if fi, err := os.Stat(path); err != nil || !fi.ModTime().Equal(fresh) {
		t.Fatalf("fresh stamp rewritten: %v %v", fi.ModTime(), err)
	}
	stale := time.Now().Add(-bufferReadRefresh - time.Second)
	if err := os.Chtimes(path, stale, stale); err != nil {
		t.Fatal(err)
	}
	markBufferRead(hub)
	if fi, err := os.Stat(path); err != nil || !fi.ModTime().After(stale) || !bufferReadRecently(hub) {
		t.Fatalf("stale stamp not renewed: %v %v", fi.ModTime(), err)
	}
}

// The intake pass is one-shot: it reads each local seat without asking the
// hub to hold the request. A long poll per seat held an idle pass for up to
// 25 s per seat, past inbox's 20 s limit.
func TestIntakePassReadsSeatsWithoutWaiting(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	fleettest.Ring(t)
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		if r.URL.Query().Get("timeout") != "" {
			time.Sleep(2 * time.Second) // a hub holds a wait while nothing is new
		}
		_ = json.NewEncoder(w).Encode(chatbuffer.Result{Posts: []chatbuffer.Post{}})
	}))
	t.Cleanup(srv.Close)
	clearBufferAbsenceForTest()
	useBuffer(t, chatbuffer.New(srv.URL, "tok"))
	host := storageHost()
	for _, id := range []string{"seat-room-a", "seat-room-b"} {
		st := &State{ID: id, Topic: id, Circle: "circle-" + id, Participants: []string{"alice@" + host, "bob@other-host"},
			Board: true, Shared: true, Status: "open", Cwd: t.TempDir(), Created: time.Now().UTC()}
		if err := st.save(); err != nil {
			t.Fatal(err)
		}
	}
	rooms, err := listSessions()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, errs := deliverBufferForLocalSeats(context.Background(), rooms, contactProfile{}); len(errs) != 0 {
		t.Fatal(errs)
	}
	elapsed := time.Since(start)
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 2 {
		t.Fatalf("hub requests = %v; want one read per seat", paths)
	}
	for _, p := range paths {
		if strings.Contains(p, "/wait") || strings.Contains(p, "timeout=") {
			t.Fatalf("one-shot pass asked the hub to wait: %s", p)
		}
	}
	if elapsed >= time.Second {
		t.Fatalf("two idle seats took %v", elapsed)
	}
}
