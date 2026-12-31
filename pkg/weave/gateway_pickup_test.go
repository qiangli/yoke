package weave

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ackClient answers each acknowledgement through onAck; the hub may have kept
// an acknowledgement whose answer never reached the machine.
type ackClient struct {
	*gatewayTestClient
	acks  atomic.Int32
	onAck func(n int32) error
}

func (c *ackClient) AppendEvent(ctx context.Context, id string, req AppendEventReq) (Event, error) {
	if req.Kind == "ack" && c.onAck != nil {
		if err := c.onAck(c.acks.Add(1)); err != nil {
			return Event{}, err
		}
	}
	return c.gatewayTestClient.AppendEvent(ctx, id, req)
}

func newPickUpClient(onAck func(int32) error) *ackClient {
	return &ackClient{gatewayTestClient: &gatewayTestClient{
		directiveMockSessionClient: &directiveMockSessionClient{},
		tasks:                      []TaskSummary{{ID: "task", Owner: "approver"}},
	}, onAck: onAck}
}

// pickUp is one drain of the request waiter: each has its own conductor.
func pickUp(t *testing.T, c *ackClient, dir string, runs *atomic.Int32, reqs ...outpostGatewayRequest) (*gatewayConductor, error) {
	t.Helper()
	g := newOwnerGatewayTestConductor(c.gatewayTestClient, dir)
	g.client = c
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
		runs.Add(1)
		return "ok", 0, true
	}
	stub := &drainFetchStub{batches: [][]outpostGatewayRequest{reqs}}
	_, err := drainGatewayRequests(context.Background(), DrainOptions{}, g, stub.fetch)
	return g, err
}

// The hub gives every directive its own key, so a cancel never carries the key
// of the request it stops. It arrives in a later drain than the request.
func TestGatewayCancelWithItsOwnKeyStopsTheRequest(t *testing.T) {
	isolateGateway(t)
	gatewayApprovalWait = 5 * time.Second
	c, dir := newPickUpClient(nil), t.TempDir()
	var runs atomic.Int32
	g, err := pickUp(t, c, dir, &runs, drainReq("task", "run-key", "cp", "a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	waitGatewayState(t, g, "run-key", "needs-approval")
	r, err := readGatewayRecord(gatewayRecordPath(dir, "run-key"))
	if err != nil {
		t.Fatal(err)
	}
	cancel := gatewayEvent(t, "ev-cancel", "task", "cancel-key", "cancel")
	if _, err := pickUp(t, c, dir, &runs, outpostGatewayRequest{TaskID: "task", Event: stampedEvent(t, cancel, "owner@example.test")}); err != nil {
		t.Fatal(err)
	}
	approve := gatewayApproveEvent(t, "ev-yes", "task", "yes-key", sessionHostName(), r.ApprovalID, r.Digest, "approve", "approver")
	if _, err := pickUp(t, c, dir, &runs, outpostGatewayRequest{TaskID: "task", Event: stampedEvent(t, approve, "approver")}); err != nil {
		t.Fatal(err)
	}
	g.wg.Wait()
	if runs.Load() != 0 {
		t.Errorf("a cancelled request ran %d times after its approval", runs.Load())
	}
	waitGatewayState(t, g, "run-key", "cancelled")
}

func TestGatewayCancelFromALaterDrainStopsTheRunningCommand(t *testing.T) {
	c, dir := newPickUpClient(nil), t.TempDir()
	g := newOwnerGatewayTestConductor(c.gatewayTestClient, dir)
	started, stopped := make(chan struct{}), make(chan struct{})
	g.execute = func(ctx context.Context, _ gatewayDirective) (string, int, bool) {
		close(started)
		select {
		case <-ctx.Done():
			close(stopped)
		case <-time.After(3 * time.Second):
		}
		return "", 1, true
	}
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "ev-run", "task", "run-key", "run")); err != nil {
		t.Fatal(err)
	}
	<-started
	var runs atomic.Int32
	cancel := gatewayEvent(t, "ev-cancel", "task", "cancel-key", "cancel")
	if _, err := pickUp(t, c, dir, &runs, outpostGatewayRequest{TaskID: "task", Event: stampedEvent(t, cancel, "owner@example.test")}); err != nil {
		t.Fatal(err)
	}
	g.wg.Wait()
	select {
	case <-stopped:
	default:
		t.Error("reported cancelled while the command kept running")
	}
	waitGatewayState(t, g, "run-key", "cancelled")
}

// The hub settled the request (cancelled or expired) after the machine fetched
// it: the acknowledgement is refused, so nothing may run, now or later.
func TestGatewayRefusedAckRunsNothing(t *testing.T) {
	c, dir := newPickUpClient(func(int32) error {
		return mapCloudboxError("409 Conflict", []byte(`{"status":"fail","message":"conflict"}`))
	}), t.TempDir()
	var runs atomic.Int32
	req := drainReq("task", "run-key", "ls")
	for range 2 {
		g, err := pickUp(t, c, dir, &runs, req)
		if err != nil {
			t.Fatal(err)
		}
		g.wg.Wait()
	}
	if runs.Load() != 0 {
		t.Errorf("ran %d times after the hub refused the pick-up", runs.Load())
	}
	r, err := readGatewayRecord(gatewayRecordPath(dir, "run-key"))
	if err != nil || r.State != "cancelled" {
		t.Errorf("record = %+v %v, want cancelled", r, err)
	}
	for _, ev := range c.snapshot() {
		t.Errorf("the hub's own answer was overwritten by %s %s", ev.Kind, ev.Detail)
	}
}

// The hub kept the acknowledgement but its answer was lost. The hub offers the
// request no more, so the machine must finish it: once.
func TestGatewayLostAckAnswerRunsOnce(t *testing.T) {
	c, dir := newPickUpClient(func(n int32) error {
		if n <= 2 { // the drain tries once more before it ends
			return errors.New("connection reset")
		}
		return nil
	}), t.TempDir()
	var runs atomic.Int32
	g, err := pickUp(t, c, dir, &runs, drainReq("task", "run-key", "ls"))
	g.wg.Wait()
	if err == nil {
		t.Error("the drain hid an unanswered acknowledgement, so nobody tries again")
	}
	if runs.Load() != 0 {
		t.Errorf("ran %d times without the hub's yes", runs.Load())
	}
	for range 2 {
		g, err = pickUp(t, c, dir, &runs) // the queue is empty
		if err != nil {
			t.Fatal(err)
		}
		g.wg.Wait()
	}
	if runs.Load() != 1 || c.acks.Load() != 3 {
		t.Errorf("runs = %d, acknowledgements = %d; want 1 and 3", runs.Load(), c.acks.Load())
	}
	waitGatewayState(t, g, "run-key", "done")
}

// A member's request refused on this machine still needs the hub's yes, or the
// refusal would replace what the hub already told the sender.
func TestGatewayRefusedAckDropsAStoredRefusal(t *testing.T) {
	c, dir := newPickUpClient(func(int32) error {
		return mapCloudboxError("409 Conflict", nil)
	}), t.TempDir()
	g := newOwnerGatewayTestConductor(c.gatewayTestClient, dir)
	g.client = c
	g.admission = func(context.Context, string, string) (bool, bool) { return false, false }
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "ev-run", "task", "run-key", "run")); err != nil {
		t.Fatal(err)
	}
	for _, ev := range c.snapshot() {
		t.Errorf("posted %s %s", ev.Kind, ev.Detail)
	}
}

// The request waiter and weave conduct share the record directory. Whatever the
// order, and with half of the first answers lost, each request runs once.
func TestGatewayBothPickUpsRunOnce(t *testing.T) {
	var lost sync.Map
	c, dir := newPickUpClient(func(n int32) error {
		if _, again := lost.LoadOrStore(n/2, true); !again && n%4 == 0 {
			return errors.New("connection reset")
		}
		return nil
	}), t.TempDir()
	ran := map[string]int{}
	var mu sync.Mutex
	collect := func(keys []string) {
		g := newOwnerGatewayTestConductor(c.gatewayTestClient, dir)
		g.client = c
		g.execute = func(_ context.Context, d gatewayDirective) (string, int, bool) {
			mu.Lock()
			ran[d.IdempotencyKey]++
			mu.Unlock()
			return "ok", 0, true
		}
		for _, key := range keys {
			_ = g.apply(context.Background(), "task-"+key, gatewayEvent(t, "ev-"+key, "task-"+key, key, "run"))
		}
		_ = g.flushOutbox(context.Background())
		g.wg.Wait()
	}
	keys := make([]string, 20)
	for i := range keys {
		b, _ := json.Marshal(i)
		keys[i] = "key-" + string(b)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { collect(keys) })
	}
	wg.Wait()
	collect(keys)
	for _, key := range keys {
		if ran[key] != 1 {
			t.Errorf("%s ran %d times, want 1", key, ran[key])
		}
	}
}

// Both pick-ups see the owner's one approval. The second must not tell the
// sender that the approval was rejected: the command ran.
func TestGatewayApprovalSeenTwiceIsOneApproval(t *testing.T) {
	isolateGateway(t)
	gatewayApprovalWait = 5 * time.Second
	c, dir := newPickUpClient(nil), t.TempDir()
	var runs atomic.Int32
	g, err := pickUp(t, c, dir, &runs, drainReq("task", "run-key", "cp", "a", "b"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := readGatewayRecord(gatewayRecordPath(dir, "run-key"))
	if err != nil {
		t.Fatal(err)
	}
	yes := gatewayApproveEvent(t, "ev-yes", "task", "yes-key", sessionHostName(), r.ApprovalID, r.Digest, "approve", "approver")
	no := gatewayApproveEvent(t, "ev-no", "task", "no-key", sessionHostName(), r.ApprovalID, r.Digest, "deny", "approver")
	refusals := func() (n int) {
		for _, ev := range c.snapshot() {
			if ev.Kind == "result" && strings.Contains(string(ev.Detail), "rejected") {
				n++
			}
		}
		return n
	}
	for range 2 {
		if _, err := pickUp(t, c, dir, &runs, outpostGatewayRequest{TaskID: "task", Event: stampedEvent(t, yes, "approver")}); err != nil {
			t.Fatal(err)
		}
	}
	g.wg.Wait()
	if runs.Load() != 1 || refusals() != 0 {
		t.Errorf("runs = %d, rejections told to the sender = %d; want 1 and 0", runs.Load(), refusals())
	}
	// A different answer after the decision is still refused.
	if _, err := pickUp(t, c, dir, &runs, outpostGatewayRequest{TaskID: "task", Event: stampedEvent(t, no, "approver")}); err != nil {
		t.Fatal(err)
	}
	if refusals() != 1 {
		t.Errorf("a contrary answer after the decision was not refused")
	}
}
