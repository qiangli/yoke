package weave

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

type drainFetchStub struct {
	mu      sync.Mutex
	batches [][]outpostGatewayRequest
	calls   int
}

func (s *drainFetchStub) fetch(_ context.Context, _ int) ([]outpostGatewayRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if len(s.batches) == 0 {
		return nil, nil
	}
	b := s.batches[0]
	s.batches = s.batches[1:]
	return b, nil
}

// drainReq is a queued request as the hub's fetch returns it: the original
// directive event for this host, authored by the owner.
func drainReq(task, key string, argv ...string) outpostGatewayRequest {
	return drainReqFor(sessionHostName(), task, key, argv...)
}

// A request without the gateway's stamp never runs, and does not hide the
// genuine one that carries the same key.
func TestDrainTakesOnlyStampedRequests(t *testing.T) {
	isolateGateway(t)
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g, count, mu := newDrainTestConductor(c, t.TempDir())
	genuine := drainReq("task", "key", "ls")
	written := genuine
	written.Event.ID = "8f0a6f0e-0000-4000-8000-000000000001"
	runs := func(batch ...outpostGatewayRequest) int {
		t.Helper()
		stub := &drainFetchStub{batches: [][]outpostGatewayRequest{batch}}
		if _, err := drainGatewayRequests(context.Background(), DrainOptions{}, g, stub.fetch); err != nil {
			t.Fatal(err)
		}
		g.wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		return *count
	}
	if n := runs(written); n != 0 {
		t.Fatalf("a request without the stamp ran %d times", n)
	}
	if n := runs(written, genuine); n != 1 {
		t.Fatalf("the genuine request ran %d times, want 1", n)
	}
}

func drainReqFor(host, task, key string, argv ...string) outpostGatewayRequest {
	d := gatewayDirective{Verb: "run", TaskID: task, IdempotencyKey: key, Host: host}
	d.Args.Argv = argv
	b, _ := json.Marshal(d)
	return outpostGatewayRequest{TaskID: task, Event: Event{ID: gatewayStampID("owner@example.test", key), Kind: "directive", Author: "owner@example.test", Detail: b}}
}

func newDrainTestConductor(c *gatewayTestClient, dir string) (*gatewayConductor, *int, *sync.Mutex) {
	g := newOwnerGatewayTestConductor(c, dir)
	var mu sync.Mutex
	count := 0
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
		mu.Lock()
		count++
		mu.Unlock()
		return "ok", 0, true
	}
	return g, &count, &mu
}

func TestDrainGatewayRequestsEmptyFetch(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g, count, _ := newDrainTestConductor(c, t.TempDir())
	stub := &drainFetchStub{}
	rep, err := drainGatewayRequests(context.Background(), DrainOptions{Limit: 5}, g, stub.fetch)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Fetched != 0 || rep.Started != 0 || *count != 0 {
		t.Fatalf("report=%+v count=%d", rep, *count)
	}
	if len(c.snapshot()) != 0 {
		t.Fatalf("events=%v", c.snapshot())
	}
}

func TestDrainGatewayRequestsTwoRequestsRunOnceEach(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g, count, _ := newDrainTestConductor(c, t.TempDir())
	stub := &drainFetchStub{batches: [][]outpostGatewayRequest{
		{drainReq("task-1", "key-1", "ls"), drainReq("task-2", "key-2", "ls")},
		{},
	}}
	rep, err := drainGatewayRequests(context.Background(), DrainOptions{Limit: 5}, g, stub.fetch)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Fetched != 2 || rep.Started != 2 || rep.Completed != 2 || *count != 2 {
		t.Fatalf("report=%+v count=%d", rep, *count)
	}
	results := 0
	for _, ev := range c.snapshot() {
		if ev.Kind == "result" {
			results++
		}
	}
	if results != 2 {
		t.Fatalf("result events=%d events=%v", results, c.snapshot())
	}
	for _, k := range []string{"key-1", "key-2"} {
		r, err := readGatewayRecord(gatewayRecordPath(g.dir, k))
		if err != nil || r.State != "done" || !r.ResultSent {
			t.Fatalf("record %s = %+v err=%v", k, r, err)
		}
	}
}

func TestDrainGatewayRequestsRepeatedFetchIdempotent(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g, count, _ := newDrainTestConductor(c, t.TempDir())
	req := drainReq("task-1", "key-1", "ls")
	stub := &drainFetchStub{batches: [][]outpostGatewayRequest{{req}, {req}, {req}}}
	rep, err := drainGatewayRequests(context.Background(), DrainOptions{}, g, stub.fetch)
	if err != nil {
		t.Fatal(err)
	}
	if *count != 1 || rep.Started != 1 {
		t.Fatalf("report=%+v count=%d", rep, *count)
	}
	// A whole second drain that re-fetches the same request still runs nothing.
	stub2 := &drainFetchStub{batches: [][]outpostGatewayRequest{{req}}}
	rep2, err := drainGatewayRequests(context.Background(), DrainOptions{}, g, stub2.fetch)
	if err != nil {
		t.Fatal(err)
	}
	if *count != 1 || rep2.Started != 0 || rep2.Skipped == 0 {
		t.Fatalf("second report=%+v count=%d", rep2, *count)
	}
	results := 0
	for _, ev := range c.snapshot() {
		if ev.Kind == "result" {
			results++
		}
	}
	if results != 1 {
		t.Fatalf("result events=%d", results)
	}
}

func TestDrainGatewayRequestsResultFailureRetriesOnNextDrain(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}, failResult: true}
	g, count, _ := newDrainTestConductor(c, t.TempDir())
	stub := &drainFetchStub{batches: [][]outpostGatewayRequest{{drainReq("task-1", "key-1", "ls")}}}
	if _, err := drainGatewayRequests(context.Background(), DrainOptions{}, g, stub.fetch); err != nil {
		t.Fatal(err)
	}
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, "key-1"))
	if err != nil || r.Result == nil || r.ResultSent {
		t.Fatalf("pending record=%+v err=%v", r, err)
	}
	c.mu.Lock()
	c.failResult = false
	c.mu.Unlock()
	stub2 := &drainFetchStub{batches: [][]outpostGatewayRequest{{}}}
	if _, err := drainGatewayRequests(context.Background(), DrainOptions{}, g, stub2.fetch); err != nil {
		t.Fatal(err)
	}
	r, err = readGatewayRecord(gatewayRecordPath(g.dir, "key-1"))
	if err != nil || !r.ResultSent || !r.TerminalStateSent {
		t.Fatalf("flushed record=%+v err=%v", r, err)
	}
	if *count != 1 {
		t.Fatalf("count=%d", *count)
	}
}

func TestDrainGatewayRequestsApprovalGatedStaysNeedsApproval(t *testing.T) {
	isolateGateway(t)
	gatewayApprovalWait = 30 * time.Second
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g, count, _ := newDrainTestConductor(c, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); g.wg.Wait() }()
	stub := &drainFetchStub{batches: [][]outpostGatewayRequest{{drainReq("task-1", "key-1", "cp")}}}
	rep, err := drainGatewayRequests(ctx, DrainOptions{}, g, stub.fetch)
	if err != nil {
		t.Fatal(err)
	}
	if rep.NeedsApproval != 1 || *count != 0 {
		t.Fatalf("report=%+v count=%d", rep, *count)
	}
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, "key-1"))
	if err != nil || r.State != "needs-approval" {
		t.Fatalf("record=%+v err=%v", r, err)
	}
}

func TestDrainGatewayRequests404ReturnsErrHubLacksRequestWait(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth=%q", r.Header.Get("Authorization"))
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	_, err := DrainGatewayRequests(context.Background(), DrainOptions{HubURL: srv.URL, Token: "tok", StateDir: t.TempDir(), Limit: 3})
	if !errors.Is(err, ErrHubLacksRequestWait) {
		t.Fatalf("err=%v", err)
	}
}

func TestDrainGatewayRequestsCtxCancelLeavesOutboxConsistent(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	started := make(chan struct{})
	var once sync.Once
	g.execute = func(ctx context.Context, d gatewayDirective) (string, int, bool) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return "interrupted", 1, true
	}
	ctx, cancel := context.WithCancel(context.Background())
	stub := &drainFetchStub{batches: [][]outpostGatewayRequest{{drainReq("task-1", "key-1", "ls")}}}
	errCh := make(chan error, 1)
	go func() {
		_, err := drainGatewayRequests(ctx, DrainOptions{}, g, stub.fetch)
		errCh <- err
	}()
	<-started
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	g.wg.Wait()
	// Record must be readable and terminal-or-pending, never corrupt, and a
	// later flush must be able to settle it.
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, "key-1"))
	if err != nil {
		t.Fatalf("record unreadable: %v", err)
	}
	if r.State != "done" && r.State != "failed" && r.State != "cancelled" {
		// Still finishing is acceptable only if a flush can settle it.
		if err := g.flushOutbox(context.Background()); err != nil {
			t.Fatalf("flush after cancel: %v record=%+v", err, r)
		}
		r, _ = readGatewayRecord(gatewayRecordPath(g.dir, "key-1"))
	}
	if r.Result == nil {
		t.Fatalf("record=%+v want result after cancelled execution returned", r)
	}
	if err := g.flushOutbox(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, err = readGatewayRecord(gatewayRecordPath(g.dir, "key-1"))
	if err != nil || !r.ResultSent || !r.TerminalStateSent {
		t.Fatalf("record=%+v err=%v", r, err)
	}
}

// The hub is an untrusted relay: a fetched request goes through the same
// admission check as weave conduct, so a caller without bashy-mcp access is
// refused and nothing runs.
func TestDrainGatewayRequestsRefusesWithoutAdmission(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g, count, _ := newDrainTestConductor(c, t.TempDir())
	g.admission = func(context.Context, string, string) (bool, bool) { return false, false }
	stub := &drainFetchStub{batches: [][]outpostGatewayRequest{{drainReq("task-1", "key-1", "ls")}}}
	if _, err := drainGatewayRequests(context.Background(), DrainOptions{}, g, stub.fetch); err != nil {
		t.Fatal(err)
	}
	if *count != 0 {
		t.Fatalf("refused request ran %d time(s)", *count)
	}
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, "key-1"))
	if err != nil || r.State != "failed" || r.Reason != "access-denied" {
		t.Fatalf("record=%+v err=%v; want failed access-denied", r, err)
	}
}

// A directive addressed to another host is ignored, as in weave conduct.
func TestDrainGatewayRequestsIgnoresOtherHost(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g, count, _ := newDrainTestConductor(c, t.TempDir())
	stub := &drainFetchStub{batches: [][]outpostGatewayRequest{{drainReqFor("some-other-host", "task-1", "key-1", "ls")}}}
	rep, err := drainGatewayRequests(context.Background(), DrainOptions{}, g, stub.fetch)
	if err != nil {
		t.Fatal(err)
	}
	if *count != 0 || rep.Started != 0 {
		t.Fatalf("other host's request ran: report=%+v count=%d", rep, *count)
	}
	if _, err := readGatewayRecord(gatewayRecordPath(g.dir, "key-1")); err == nil {
		t.Fatal("a record was created for another host's request")
	}
}

var _ = time.Second
