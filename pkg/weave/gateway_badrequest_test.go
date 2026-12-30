package weave

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// taskClient answers what is posted to one task; the others work.
type taskClient struct {
	*gatewayTestClient
	answer func(task, kind string) error
	posted []string // task, kind and detail of what the hub accepted
}

func (c *taskClient) AppendEvent(ctx context.Context, task string, req AppendEventReq) (Event, error) {
	c.mu.Lock()
	err := c.answer(task, req.Kind)
	if err == nil {
		c.posted = append(c.posted, task+" "+req.Kind+" "+string(req.Detail))
	}
	c.mu.Unlock()
	if err != nil {
		return Event{}, err
	}
	return c.gatewayTestClient.AppendEvent(ctx, task, req)
}

func (c *taskClient) told(task, text string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.posted {
		if strings.HasPrefix(p, task+" state ") && strings.Contains(p, text) {
			return true
		}
	}
	return false
}

func hubSays(status string) error {
	if status == "" {
		return nil
	}
	return mapCloudboxError(status, nil)
}

func drainTasks(c *taskClient, dir string, ran *[2]atomic.Int32, reqs ...outpostGatewayRequest) error {
	g := newOwnerGatewayTestConductor(c, dir)
	g.execute = func(_ context.Context, d gatewayDirective) (string, int, bool) {
		if d.TaskID == "bad" {
			ran[0].Add(1)
		} else {
			ran[1].Add(1)
		}
		return "ok", 0, true
	}
	stub := &drainFetchStub{batches: [][]outpostGatewayRequest{reqs}}
	_, err := drainGatewayRequests(context.Background(), DrainOptions{}, g, stub.fetch)
	g.wg.Wait()
	return err
}

// badFirst returns a key for each task such that the bad one's record is read
// first: the outbox goes by file name.
func badFirst(dir string) (bad, good string) {
	bad, good = "key-a", "key-b"
	if gatewayRecordPath(dir, bad) > gatewayRecordPath(dir, good) {
		bad, good = good, bad
	}
	return bad, good
}

// One request whose acknowledgement always fails must not keep the others from
// running, whether they are just fetched or owed from an earlier drain.
func TestGatewayBadRequestDoesNotBlockTheOthers(t *testing.T) {
	for _, tc := range []struct {
		status string
		ends   bool
	}{
		{"400 Bad Request", true}, {"403 Forbidden", true}, {"404 Not Found", true}, {"413 Request Entity Too Large", true},
		{"401 Unauthorized", false}, {"408 Request Timeout", false}, {"429 Too Many Requests", false}, {"503 Service Unavailable", false},
	} {
		for _, owed := range []bool{false, true} {
			name := tc.status[:3] + map[bool]string{false: " fetched", true: " owed"}[owed]
			t.Run(name, func(t *testing.T) {
				dir := t.TempDir()
				bad, good := badFirst(dir)
				var ran [2]atomic.Int32
				c := &taskClient{gatewayTestClient: newPickUpClient(nil).gatewayTestClient}
				reqs := []outpostGatewayRequest{drainReq("bad", bad, "ls"), drainReq("good", good, "ls")}
				if owed {
					c.answer = func(string, string) error { return errors.New("connection reset") }
					for _, r := range reqs {
						_ = drainTasks(c, dir, &ran, r)
					}
					reqs = nil
				}
				c.answer = func(task, _ string) error {
					if task == "bad" {
						return hubSays(tc.status)
					}
					return nil
				}
				// An owed claim that ended leaves nothing to try again.
				if err := drainTasks(c, dir, &ran, reqs...); err == nil && !(owed && tc.ends) {
					t.Error("the drain hid the failure")
				}
				if ran[0].Load() != 0 || ran[1].Load() != 1 {
					t.Errorf("bad ran %d, good ran %d; want 0 and 1", ran[0].Load(), ran[1].Load())
				}
				r, err := readGatewayRecord(gatewayRecordPath(dir, bad))
				if err != nil {
					t.Fatal(err)
				}
				if ended := r.AckOwed == nil && r.State == "cancelled"; ended != tc.ends {
					t.Errorf("claim ended = %v (%s), want %v", ended, r.State, tc.ends)
				}
				// The hub recovers. An ended claim stays ended and the sender
				// learns it; one that was only late runs, once.
				c.answer = func(string, string) error { return nil }
				for range 2 {
					if err := drainTasks(c, dir, &ran, drainReq("bad", bad, "ls")); err != nil {
						t.Error(err)
					}
				}
				want := int32(1)
				if tc.ends {
					want = 0
				}
				if ran[0].Load() != want || ran[1].Load() != 1 {
					t.Errorf("after recovery bad ran %d, good ran %d; want %d and 1", ran[0].Load(), ran[1].Load(), want)
				}
				if tc.ends && !c.told("bad", tc.status[:3]) {
					t.Errorf("the sender was not told why it did not run: %q", c.posted)
				}
			})
		}
	}
}

func TestGatewayUnreadableRecordDoesNotBlockTheOthers(t *testing.T) {
	dir := t.TempDir()
	bad, good := badFirst(dir)
	var ran [2]atomic.Int32
	c := &taskClient{gatewayTestClient: newPickUpClient(nil).gatewayTestClient}
	c.answer = func(string, string) error { return errors.New("connection reset") }
	_ = drainTasks(c, dir, &ran, drainReq("good", good, "ls"))
	if err := os.WriteFile(gatewayRecordPath(dir, bad), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.answer = func(string, string) error { return nil }
	// The bad key is offered too, ahead of a new good request.
	err := drainTasks(c, dir, &ran, drainReq("bad", bad, "ls"), drainReq("good", "key-new", "ls"))
	if err == nil {
		t.Error("the drain hid the unreadable record")
	}
	if ran[0].Load() != 0 || ran[1].Load() != 2 {
		t.Errorf("bad ran %d, good ran %d; want 0 and 2", ran[0].Load(), ran[1].Load())
	}
}

// A result the hub refuses for good must not hold back a waiting request.
func TestGatewayRefusedOutcomeDoesNotBlockTheOthers(t *testing.T) {
	dir := t.TempDir()
	bad, good := badFirst(dir)
	var ran [2]atomic.Int32
	c := &taskClient{gatewayTestClient: newPickUpClient(nil).gatewayTestClient}
	c.answer = func(task, kind string) error {
		if task == "bad" && kind != "ack" && kind != "result" {
			return hubSays("404 Not Found")
		}
		if task == "good" {
			return errors.New("connection reset")
		}
		return nil
	}
	_ = drainTasks(c, dir, &ran, drainReq("bad", bad, "ls"))
	_ = drainTasks(c, dir, &ran, drainReq("good", good, "ls"))
	before := c.answer
	c.answer = func(task, kind string) error {
		if task == "good" {
			return nil
		}
		return before(task, kind)
	}
	_ = drainTasks(c, dir, &ran)
	if ran[0].Load() != 1 || ran[1].Load() != 1 {
		t.Errorf("bad ran %d, good ran %d; want 1 and 1", ran[0].Load(), ran[1].Load())
	}
}

// The hub has the acknowledgement, the machine never got the answer and was
// off. The hub does not expire the request any more, so the machine must.
func TestGatewayOldClaimExpiresInsteadOfRunning(t *testing.T) {
	for _, tc := range []struct {
		age  time.Duration
		runs int32
	}{{23 * time.Hour, 1}, {25 * time.Hour, 0}, {48 * time.Hour, 0}} {
		t.Run(tc.age.String(), func(t *testing.T) {
			dir := t.TempDir()
			var ran [2]atomic.Int32
			c := &taskClient{gatewayTestClient: newPickUpClient(nil).gatewayTestClient}
			c.answer = func(string, string) error { return errors.New("connection reset") }
			req := drainReq("good", "key", "ls")
			req.Event.Created = time.Now().Add(-tc.age)
			_ = drainTasks(c, dir, &ran, req)
			c.answer = func(string, string) error { return nil }
			for range 2 {
				if err := drainTasks(c, dir, &ran); err != nil {
					t.Fatal(err)
				}
			}
			if ran[1].Load() != tc.runs {
				t.Errorf("ran %d times, want %d", ran[1].Load(), tc.runs)
			}
			if expired := c.told("good", "Expired"); expired != (tc.runs == 0) {
				t.Errorf("sender told it expired = %v: %q", expired, c.posted)
			}
		})
	}
}

// weave conduct goes task by task: a bad one must not hide the next.
func TestGatewayPollGoesOnAfterABadTask(t *testing.T) {
	c := &taskClient{gatewayTestClient: newPickUpClient(nil).gatewayTestClient}
	c.tasks = []TaskSummary{{ID: "bad"}, {ID: "good"}}
	c.answer = func(task, _ string) error {
		if task == "bad" {
			return hubSays("403 Forbidden")
		}
		return nil
	}
	pc := &pollClient{taskClient: c, events: map[string]Event{
		"bad": gatewayEvent(t, "ev-1", "bad", "key-1", "run"), "good": gatewayEvent(t, "ev-2", "good", "key-2", "run"),
	}}
	for task, ev := range pc.events {
		pc.events[task] = stampedEvent(t, ev, "owner@example.test")
	}
	g := newOwnerGatewayTestConductor(pc, t.TempDir())
	var runs atomic.Int32
	g.execute = func(_ context.Context, d gatewayDirective) (string, int, bool) {
		if d.TaskID == "good" {
			runs.Add(1)
		}
		return "ok", 0, true
	}
	if err := g.poll(context.Background()); err == nil {
		t.Error("the poll hid the failure")
	}
	g.wg.Wait()
	if runs.Load() != 1 {
		t.Errorf("good ran %d times, want 1", runs.Load())
	}
}

type pollClient struct {
	*taskClient
	events map[string]Event
}

func (c *pollClient) GetEvents(_ context.Context, task, since string, _ int) (EventsResponse, error) {
	if since != "" {
		return EventsResponse{Cursor: since}, nil
	}
	return EventsResponse{Events: []Event{c.events[task]}, Cursor: "c1"}, nil
}
