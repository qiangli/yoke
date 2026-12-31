package weave

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/chat"
)

type gatewayTestClient struct {
	*directiveMockSessionClient
	mu         sync.Mutex
	events     []AppendEventReq
	failResult bool
	failTask   string
	tasks      []TaskSummary
}

func newOwnerGatewayTestConductor(c SessionClient, dir string) *gatewayConductor {
	g := newGatewayConductor(c, dir)
	g.admission = func(context.Context, string, string) (bool, bool) { return true, true }
	g.plan = fakeGatewayPlan
	return g
}

// fakeGatewayPlan stands in for `bashy gateway plan`: read runs, write needs
// approval, destroy (and the other never effects) and unknown names are
// refused, mirroring the shipped group table.
func fakeGatewayPlan(_ context.Context, d gatewayDirective) (gatewayPlanInfo, string, int) {
	entry, ok := atlas.Lookup(d.Args.Argv[0])
	if !ok {
		return gatewayPlanInfo{}, "run_tool: unknown command; call list_tools", 127
	}
	effects := atlas.NarrowEffects(d.Args.Argv, entry.Effects)
	group := "allow"
	for _, e := range effects {
		switch e {
		case atlas.EffDestroy, atlas.EffCred, "priv":
			return gatewayPlanInfo{}, "never group; run it at the machine", 126
		case atlas.EffWrite, atlas.EffExec, atlas.EffSpend, atlas.EffNet:
			if e != atlas.EffNet {
				group = "approve"
			}
		}
	}
	info := gatewayPlanInfo{Group: group, Effects: effects}
	if group == "approve" {
		info.Plan, info.Digest = "command "+d.Args.Argv[0], "digest-"+d.Args.Argv[0]
	}
	return info, "", 0
}

func (c *gatewayTestClient) ListTasks(context.Context) ([]TaskSummary, error) {
	return c.tasks, nil
}

// isolateGateway points the ask approval store and the room timeline at
// private tempdirs, so gateway approvals never touch the operator's state.
func isolateGateway(t *testing.T) {
	t.Helper()
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	oldWait := gatewayApprovalWait
	t.Cleanup(func() { gatewayApprovalWait = oldWait })
}

func (c *gatewayTestClient) AppendEvent(_ context.Context, id string, req AppendEventReq) (Event, error) {
	c.mu.Lock()
	if req.Kind == "result" && (c.failResult || (id != "" && id == c.failTask)) {
		c.mu.Unlock()
		return Event{}, errors.New("temporary write failure")
	}
	c.events = append(c.events, req)
	c.mu.Unlock()
	return Event{}, nil
}

func (c *gatewayTestClient) snapshot() []AppendEventReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]AppendEventReq(nil), c.events...)
}

func gatewayEvent(t *testing.T, id, task, key, verb string) Event {
	t.Helper()
	d := gatewayDirective{Verb: verb, TaskID: task, IdempotencyKey: key, Host: sessionHostName()}
	d.Args.Argv = []string{"ls"}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return Event{ID: id, Kind: "directive", Detail: b}
}

// stampedEvent gives ev the author and event ID the gateway writes.
func stampedEvent(t *testing.T, ev Event, author string) Event {
	t.Helper()
	var d gatewayDirective
	if err := json.Unmarshal(ev.Detail, &d); err != nil {
		t.Fatal(err)
	}
	ev.Author, ev.ID = author, gatewayStampID(author, d.IdempotencyKey)
	return ev
}

// The task feed holds what any client with write access put there. The poll
// takes a run and its approval only with the gateway's own stamp.
func TestGatewayPollTakesOnlyStampedDirectives(t *testing.T) {
	isolateGateway(t)
	gatewayApprovalWait = 5 * time.Second
	const owner = "owner@example.test"
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}, tasks: []TaskSummary{{ID: "task", Owner: owner}}}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	var runs atomic.Int32
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) { runs.Add(1); return "ok", 0, true }
	poll := func(ev Event) {
		t.Helper()
		c.eventsByCursor = map[string]EventsResponse{"": {Events: []Event{ev}}}
		if err := g.poll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	written := gatewayEvent(t, uuid.NewString(), "task", "written", "run")
	written.Author = owner
	poll(written)
	g.wg.Wait()
	if _, err := readGatewayRecord(gatewayRecordPath(g.dir, "written")); err == nil || runs.Load() != 0 {
		t.Fatalf("a run without the gateway's stamp was taken (runs %d)", runs.Load())
	}

	id, digest := gatewayGatedRun(t, g, c, "task", "key", []string{"cp", "a", "b"})
	yes := gatewayApproveEvent(t, uuid.NewString(), "task", "yes", sessionHostName(), id, digest, "approve", owner)
	poll(yes)
	if _, decided := ask.LoadDecision(id); decided {
		t.Fatal("an approval without the gateway's stamp was accepted")
	}
	poll(stampedEvent(t, yes, owner))
	g.wg.Wait()
	if runs.Load() != 1 {
		t.Fatalf("the owner's own approval ran the command %d times, want 1", runs.Load())
	}
}

func waitGatewayState(t *testing.T, g *gatewayConductor, key, want string) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		r, err := readGatewayRecord(gatewayRecordPath(g.dir, key))
		if err == nil && r.State == want {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("state = %q, want %q", r.State, want)
		case <-time.After(time.Millisecond):
		}
	}
}

func TestGatewayPollSettlesToolsMissingFromOldConductor(t *testing.T) {
	for _, tc := range []struct{ verb, tool, name string }{
		// A current gateway can send room verbs absent from an older dispatch table.
		{"room_future", "", "room_future"},
		{"run", "shape_autonomy_future", "shape_autonomy_future"},
		{"run", "shape_handoff_future", "shape_handoff_future"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const author, key = "member@example.test", "key"
			taskID := uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:task:"+author+":"+key)).String()
			d := gatewayDirective{TaskID: taskID, Host: sessionHostName(), Verb: tc.verb, IdempotencyKey: key}
			d.Args.Tool = tc.tool
			d.Args.Argv = []string{"shape", "status", "notes", "--json"}
			raw, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			ev := Event{Kind: "directive", Author: author, Detail: raw,
				ID: uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:"+author+":"+key)).String()}
			c := &gatewayTestClient{
				directiveMockSessionClient: &directiveMockSessionClient{eventsByCursor: map[string]EventsResponse{
					"": {Events: []Event{ev, ev}, Cursor: "next"},
				}},
				tasks: []TaskSummary{{ID: taskID}},
			}
			g := newOwnerGatewayTestConductor(c, t.TempDir())
			executed := false
			g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
				executed = true
				return "", 0, false
			}
			if tc.tool == "" {
				forged := ev
				forged.ID = uuid.NewString()
				if err := g.apply(context.Background(), taskID, forged); err != nil || len(c.snapshot()) != 0 {
					t.Fatalf("ordinary event settled a task: %v, events = %v", err, c.snapshot())
				}
			}
			if err := g.poll(context.Background()); err != nil {
				t.Fatal(err)
			}
			g.wg.Wait()
			if executed {
				t.Fatal("unsupported tool executed")
			}
			cursor, err := os.ReadFile(gatewayCursorPath(g.dir, taskID))
			if err != nil || string(cursor) != "next" {
				t.Fatalf("cursor = %q, err = %v", cursor, err)
			}
			var results, states int
			for _, emitted := range c.snapshot() {
				switch emitted.Kind {
				case "result":
					results++
					var got gatewayResult
					if err := json.Unmarshal(emitted.Detail, &got); err != nil || got.Exit == 0 || !got.Verified ||
						got.Text != "host bashy too old for "+tc.name+"; upgrade bashy" {
						t.Fatalf("result = %+v, err = %v", got, err)
					}
				case "state":
					states++
					if string(emitted.Detail) != `{"reason":"unsupported-tool","state":"failed"}` {
						t.Fatalf("state = %s", emitted.Detail)
					}
				}
			}
			if results != 1 || states != 1 {
				t.Fatalf("result events = %d, state events = %d", results, states)
			}
		})
	}
}

func TestGatewayDuplicateKeyKeepsFirstTask(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	g.execute = func(ctx context.Context, d gatewayDirective) (string, int, bool) {
		started <- struct{}{}
		<-release
		return "ok", 0, true
	}
	if err := g.apply(context.Background(), "task-a", gatewayEvent(t, "1", "task-a", "same", "run")); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := g.apply(context.Background(), "task-b", gatewayEvent(t, "2", "task-b", "same", "run")); err != nil {
		t.Fatal(err)
	}
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, "same"))
	if err != nil {
		t.Fatal(err)
	}
	if r.TaskID != "task-a" {
		t.Fatalf("task id = %q", r.TaskID)
	}
	select {
	case <-started:
		t.Fatal("duplicate executed")
	default:
	}
	close(release)
	g.wg.Wait()
	waitGatewayState(t, g, "same", "done")
}

func TestGatewayCancelRaceSuppressesResult(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	started := make(chan struct{})
	cancelled := make(chan struct{})
	release := make(chan struct{})
	g.execute = func(ctx context.Context, d gatewayDirective) (string, int, bool) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		<-release
		return "claimed success", 0, false
	}
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "1", "task", "key", "delegate")); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "2", "task", "key", "cancel")); err != nil {
		t.Fatal(err)
	}
	<-cancelled
	close(release)
	g.wg.Wait()
	waitGatewayState(t, g, "key", "cancelled")
	for _, ev := range c.snapshot() {
		if ev.Kind == "result" {
			t.Fatal("cancelled task emitted result")
		}
	}
}

func TestGatewayCancelBeforeRunReservesKey(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
		t.Fatal("cancelled task executed")
		return "", 0, false
	}
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "cancel", "task", "key", "cancel")); err != nil {
		t.Fatal(err)
	}
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "run", "task", "key", "run")); err != nil {
		t.Fatal(err)
	}
	waitGatewayState(t, g, "key", "cancelled")
}

func TestGatewayResultEventsMarkVerification(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) { return "worker says done", 0, false }
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "1", "task", "key", "delegate")); err != nil {
		t.Fatal(err)
	}
	waitGatewayState(t, g, "key", "done")
	g.wg.Wait()
	kinds := []string{}
	for _, ev := range c.snapshot() {
		kinds = append(kinds, ev.Kind)
		if ev.Kind == "result" {
			var result struct {
				Text     string `json:"text"`
				Exit     int    `json:"exit"`
				Verified bool   `json:"verified"`
			}
			if err := json.Unmarshal(ev.Detail, &result); err != nil {
				t.Fatal(err)
			}
			if result.Text != "worker says done" || result.Exit != 0 || result.Verified {
				t.Fatalf("result = %+v", result)
			}
		}
	}
	if len(kinds) != 5 || kinds[0] != "ack" || kinds[1] != "state" || kinds[2] != "state" || kinds[3] != "result" || kinds[4] != "state" {
		t.Fatalf("event kinds = %v", kinds)
	}
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "late-cancel", "task", "key", "cancel")); err != nil {
		t.Fatal(err)
	}
	waitGatewayState(t, g, "key", "done")
	for _, ev := range c.snapshot()[len(kinds):] {
		if ev.Kind != "ack" {
			t.Fatal("late cancel changed a completed task")
		}
	}
}

func TestSubscriptionWorkerEnvExcludesMeteredCredentials(t *testing.T) {
	got := chat.ScrubDelegateEnv([]string{
		"OPENAI_API_KEY=masked", "ANTHROPIC_API_KEY=masked",
		"OTHER_AUTH_TOKEN=masked", "AWS_REGION=masked", "ANTHROPIC_BASE_URL=masked",
		"CLAUDE_CODE_OAUTH_TOKEN=opaque", "PATH=/bin",
	})
	if len(got) != 2 || got[0] != "CLAUDE_CODE_OAUTH_TOKEN=opaque" || got[1] != "PATH=/bin" {
		t.Fatalf("unexpected environment variable names after filtering")
	}
}

func TestGatewayRunEffectGate(t *testing.T) {
	for _, tc := range []struct {
		name, verb  string
		runs        bool
		state       string
		reason      string
		needsSearch bool
	}{
		{"read", "ls", true, "done", "", false},
		// Owner decision 2026-12-09: the never group is refused, not approved.
		{"destroy", "rm", false, "failed", "gateway-refused", false},
		{"write", "cp", false, "needs-approval", "", true},
		{"missing-effects", "cp", false, "needs-approval", "", true},
		{"unknown", "not-an-atlas-verb", false, "failed", "gateway-refused", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateGateway(t)
			gatewayApprovalWait = 5 * time.Second
			c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
			g := newOwnerGatewayTestConductor(c, t.TempDir())
			if tc.name == "missing-effects" {
				g.plan = func(ctx context.Context, d gatewayDirective) (gatewayPlanInfo, string, int) {
					info, text, exit := fakeGatewayPlan(ctx, d)
					info.Effects = nil
					return info, text, exit
				}
			}
			runs := 0
			g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
				runs++
				return "ok", 0, true
			}
			ev := gatewayEvent(t, "1", "task", "key", "run")
			var d gatewayDirective
			if err := json.Unmarshal(ev.Detail, &d); err != nil {
				t.Fatal(err)
			}
			d.Args.Argv = []string{tc.verb}
			ev.Detail, _ = json.Marshal(d)
			if err := g.apply(context.Background(), "task", ev); err != nil {
				t.Fatal(err)
			}
			if tc.needsSearch {
				waitGatewayState(t, g, "key", tc.state)
			} else {
				g.wg.Wait()
			}
			if (runs == 1) != tc.runs {
				t.Fatalf("execute calls = %d", runs)
			}
			r, err := readGatewayRecord(gatewayRecordPath(g.dir, "key"))
			if err != nil {
				t.Fatal(err)
			}
			if r.State != tc.state || (tc.reason != "" && r.Reason != tc.reason) {
				t.Fatalf("record = %+v", r)
			}
			if tc.needsSearch {
				// The approval event is posted after the record reaches its
				// state, so a single snapshot raced it under load ("gated run
				// emitted no approval event"). Wait for it.
				deadline := time.Now().Add(10 * time.Second)
				for !hasApprovalEvent(c.snapshot()) && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				found := false
				for _, emitted := range c.snapshot() {
					if emitted.Kind != "approval" {
						continue
					}
					var approval struct {
						ApprovalID string   `json:"approval_id"`
						Digest     string   `json:"digest"`
						Summary    string   `json:"summary"`
						Effects    []string `json:"effects"`
					}
					if err := json.Unmarshal(emitted.Detail, &approval); err != nil {
						t.Fatal(err)
					}
					if approval.ApprovalID == "" || approval.Digest == "" || approval.Summary == "" || (len(approval.Effects) == 0) != (tc.name == "missing-effects") {
						t.Fatalf("approval event = %+v", approval)
					}
					found = true
				}
				if !found {
					t.Fatal("gated run emitted no approval event")
				}
				// Who reads the state must find what to approve: the
				// approval is posted before the state that points to it.
				asked := false
				for _, emitted := range c.snapshot() {
					if emitted.Kind == "approval" {
						asked = true
					}
					if emitted.Kind == "state" && strings.Contains(string(emitted.Detail), `"needs-approval"`) && !asked {
						t.Fatal("the state needs-approval was posted before its approval")
					}
				}
			}
			if tc.needsSearch {
				// Release the waiter with a cancellation instead of
				// waiting out the approval timeout.
				if err := g.apply(context.Background(), "task", gatewayEvent(t, "cancel", "task", "key", "cancel")); err != nil {
					t.Fatal(err)
				}
			}
			g.wg.Wait()
		})
	}
}

func TestGatewaySubscriptionArgs(t *testing.T) {
	if len(chat.DelegateSubscriptionArgs("claude")) == 0 || len(chat.DelegateSubscriptionArgs("codex")) == 0 {
		t.Fatal("subscription login arguments missing")
	}
}

func TestGatewayAckUsesDirectiveSequence(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	ev := gatewayEvent(t, "event-id", "task", "key", "say")
	ev.Seq = 42
	if err := g.apply(context.Background(), "task", ev); err != nil {
		t.Fatal(err)
	}
	var ack struct {
		DirectiveSeq int64 `json:"directive_seq"`
	}
	if err := json.Unmarshal(c.snapshot()[0].Detail, &ack); err != nil {
		t.Fatal(err)
	}
	if ack.DirectiveSeq != 42 {
		t.Fatalf("directive_seq = %d", ack.DirectiveSeq)
	}
}

func TestGatewayResultRetriesAfterWriteFailure(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}, failResult: true}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) { return "done", 0, true }
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "1", "task", "key", "run")); err != nil {
		t.Fatal(err)
	}
	g.wg.Wait()
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Result == nil || r.ResultSent {
		t.Fatalf("result was not left pending: %+v", r)
	}
	c.mu.Lock()
	c.failResult = false
	c.mu.Unlock()
	if err := g.poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, err = readGatewayRecord(gatewayRecordPath(g.dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	if !r.ResultSent || !r.TerminalStateSent {
		t.Fatalf("outbox did not flush: %+v", r)
	}
}

// gatewayGatedRun starts a gated run and returns the approval binding its
// published approval event carries.
func gatewayGatedRun(t *testing.T, g *gatewayConductor, c *gatewayTestClient, task, key string, argv []string) (approvalID, digest string) {
	t.Helper()
	ev := gatewayEvent(t, "1", task, key, "run")
	var d gatewayDirective
	if err := json.Unmarshal(ev.Detail, &d); err != nil {
		t.Fatal(err)
	}
	d.Args.Argv = argv
	ev.Detail, _ = json.Marshal(d)
	if err := g.apply(context.Background(), task, ev); err != nil {
		t.Fatal(err)
	}
	waitGatewayState(t, g, key, "needs-approval")
	deadline := time.After(2 * time.Second)
	for {
		// The record is written before its event is sent. A caller that counts
		// events next must not meet that one late.
		events := c.snapshot()
		if !slices.ContainsFunc(events, func(e AppendEventReq) bool {
			return e.Kind == "state" && strings.Contains(string(e.Detail), `"needs-approval"`)
		}) {
			events = nil
		}
		for _, emitted := range events {
			if emitted.Kind != "approval" {
				continue
			}
			var approval struct {
				ApprovalID string `json:"approval_id"`
				Digest     string `json:"digest"`
			}
			if err := json.Unmarshal(emitted.Detail, &approval); err != nil {
				t.Fatal(err)
			}
			if approval.ApprovalID != "" {
				return approval.ApprovalID, approval.Digest
			}
		}
		select {
		case <-deadline:
			t.Fatal("no approval event with an id")
		case <-time.After(time.Millisecond):
		}
	}
}

func gatewayApproveEvent(t *testing.T, id, task, key, host, approvalID, digest, decision, author string) Event {
	t.Helper()
	d := gatewayDirective{Verb: "approve", TaskID: task, IdempotencyKey: key, Host: host}
	d.Args.ApprovalID = approvalID
	d.Args.Digest = digest
	d.Args.Decision = decision
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return Event{ID: id, Kind: "directive", Author: author, Detail: b}
}

// A matching digest settles through ApplyRemote and the gated run executes
// exactly once.
func TestGatewayApproveDigestSettles(t *testing.T) {
	isolateGateway(t)
	gatewayApprovalWait = 5 * time.Second
	c := &gatewayTestClient{
		directiveMockSessionClient: &directiveMockSessionClient{},
		tasks:                      []TaskSummary{{ID: "task", Owner: "approver"}},
	}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	runs := 0
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
		runs++
		return "shaped", 0, true
	}
	approvalID, digest := gatewayGatedRun(t, g, c, "task", "key", []string{"cp", "a", "b"})
	if approvalID == "" || digest == "" {
		t.Fatal("approval event carries no binding")
	}
	ev := gatewayApproveEvent(t, "2", "task", "key", sessionHostName(), approvalID, digest, "approve", "approver")
	if err := g.apply(context.Background(), "task", ev); err != nil {
		t.Fatal(err)
	}
	g.wg.Wait()
	if runs != 1 {
		t.Fatalf("execute calls = %d, want 1", runs)
	}
	waitGatewayState(t, g, "key", "done")
}

// A stale digest fails closed: the decision is refused and the candidate
// never executes.
func TestGatewayStaleDigestRefused(t *testing.T) {
	isolateGateway(t)
	gatewayApprovalWait = 5 * time.Second
	c := &gatewayTestClient{
		directiveMockSessionClient: &directiveMockSessionClient{},
		tasks:                      []TaskSummary{{ID: "task", Owner: "approver"}},
	}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	executed := false
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
		executed = true
		return "must not run", 0, true
	}
	approvalID, _ := gatewayGatedRun(t, g, c, "task", "key", []string{"cp", "a", "b"})
	ev := gatewayApproveEvent(t, "2", "task", "key", sessionHostName(), approvalID, strings.Repeat("0", 64), "approve", "approver")
	if err := g.apply(context.Background(), "task", ev); err != nil {
		t.Fatal(err)
	}
	// The refusal surfaces as an error result; the approval stays undecided.
	foundRefusal := false
	for _, emitted := range c.snapshot() {
		if emitted.Kind != "result" {
			continue
		}
		var result struct {
			Text string `json:"text"`
			Exit int    `json:"exit"`
		}
		if err := json.Unmarshal(emitted.Detail, &result); err != nil {
			t.Fatal(err)
		}
		if result.Exit == 1 && strings.Contains(result.Text, "does not match") {
			foundRefusal = true
		}
	}
	if !foundRefusal {
		t.Fatal("stale digest produced no refusal result")
	}
	if _, decided := ask.LoadDecision(approvalID); decided {
		t.Fatal("stale digest decided the approval")
	}
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	if r.State != "needs-approval" || executed {
		t.Fatalf("stale digest moved the task: %+v executed=%v", r, executed)
	}
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "cancel", "task", "key", "cancel")); err != nil {
		t.Fatal(err)
	}
	g.wg.Wait()
}

// A decision naming another host never settles here.
func TestGatewayWrongHostRefused(t *testing.T) {
	isolateGateway(t)
	gatewayApprovalWait = 5 * time.Second
	c := &gatewayTestClient{
		directiveMockSessionClient: &directiveMockSessionClient{},
		tasks:                      []TaskSummary{{ID: "task", Owner: "approver"}},
	}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
		t.Fatal("a foreign decision must not execute the candidate")
		return "", 0, false
	}
	approvalID, digest := gatewayGatedRun(t, g, c, "task", "key", []string{"cp", "a", "b"})
	before := len(c.snapshot())
	ev := gatewayApproveEvent(t, "2", "task", "key", "some-other-host", approvalID, digest, "approve", "approver")
	if err := g.apply(context.Background(), "task", ev); err != nil {
		t.Fatal(err)
	}
	if _, decided := ask.LoadDecision(approvalID); decided {
		t.Fatal("a foreign host decided the approval")
	}
	if got := len(c.snapshot()); got != before {
		t.Fatalf("foreign directive emitted %d events", got-before)
	}
	// The explicit host check refuses even a direct call.
	if err := g.approve(context.Background(), ev, gatewayApproveDirective(t, ev)); err != nil {
		t.Fatal(err)
	}
	refused := false
	for _, emitted := range c.snapshot()[before:] {
		if emitted.Kind != "result" {
			continue
		}
		var result struct {
			Text string `json:"text"`
			Exit int    `json:"exit"`
		}
		if err := json.Unmarshal(emitted.Detail, &result); err != nil {
			t.Fatal(err)
		}
		if result.Exit == 1 && strings.Contains(result.Text, "not for this host") {
			refused = true
		}
	}
	if !refused {
		t.Fatal("direct approve for another host was not refused")
	}
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "cancel", "task", "key", "cancel")); err != nil {
		t.Fatal(err)
	}
	g.wg.Wait()
}

func gatewayApproveDirective(t *testing.T, ev Event) gatewayDirective {
	t.Helper()
	var d gatewayDirective
	if err := json.Unmarshal(ev.Detail, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// An approval nobody answers is denied after the bounded wait: the task ends
// cancelled and the candidate never executes.
func TestGatewayUnansweredDenial(t *testing.T) {
	isolateGateway(t)
	gatewayApprovalWait = 150 * time.Millisecond
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
		t.Fatal("an unanswered approval must not execute the candidate")
		return "", 0, false
	}
	approvalID, _ := gatewayGatedRun(t, g, c, "task", "key", []string{"cp", "a", "b"})
	g.wg.Wait()
	r, err := readGatewayRecord(gatewayRecordPath(g.dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	if r.State != "cancelled" || r.Reason != "approval-unanswered" {
		t.Fatalf("record = %+v", r)
	}
	dec, ok := ask.LoadDecision(approvalID)
	if !ok || dec.Verdict != ask.VerdictDeny || dec.Via != ask.ViaTimeout {
		t.Fatalf("unanswered approval was not denied: %+v %v", dec, ok)
	}
}

func hasApprovalEvent(events []AppendEventReq) bool {
	for _, e := range events {
		if e.Kind == "approval" {
			return true
		}
	}
	return false
}

func TestGatewayMemberApproval(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/hosts/self/grants" || r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "invalid grant request", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{"owner":"owner","members":[{"email":"member","circle":"team"}],"apps":{"bashy-mcp":[{"circles":["team"]}]}}`)
	}))
	defer server.Close()
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	dir := filepath.Join(cfg, "outpost")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"attachments":[{"endpoint":%q,"token":"test-token"}]}`, server.URL)
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"run", "delegate"} {
		t.Run(verb, func(t *testing.T) {
			isolateGateway(t)
			c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}, tasks: []TaskSummary{{ID: "task", Owner: "member"}}}
			g := newGatewayConductor(c, t.TempDir())
			g.plan = fakeGatewayPlan
			runs := 0
			g.execute = func(context.Context, gatewayDirective) (string, int, bool) { runs++; return "ok", 0, true }
			d := gatewayDirective{Verb: verb, TaskID: "task", IdempotencyKey: "key", Host: sessionHostName(), Caller: "owner"}
			d.Args.Argv = []string{"python"}
			d.Args.Worker, d.Args.Prompt = "worker", "test prompt"
			body, _ := json.Marshal(d)
			ctx, cancel := context.WithCancel(context.Background())
			defer func() { cancel(); g.wg.Wait() }()
			denied := d
			denied.TaskID, denied.IdempotencyKey = "other-task", "other-key"
			deniedBody, _ := json.Marshal(denied)
			if err := g.apply(ctx, denied.TaskID, Event{Author: "stranger", Detail: deniedBody}); err != nil {
				t.Fatal(err)
			}
			waitGatewayState(t, g, denied.IdempotencyKey, "failed")
			if err := g.apply(ctx, "task", Event{Author: "member", Detail: body}); err != nil {
				t.Fatal(err)
			}
			waitGatewayState(t, g, "key", "needs-approval")
			record, err := readGatewayRecord(gatewayRecordPath(g.dir, "key"))
			if err != nil {
				t.Fatal(err)
			}
			authors := []string{"stranger", "member"}
			if verb == "run" {
				authors = append(authors, "owner")
			}
			for _, author := range authors {
				ev := gatewayApproveEvent(t, author, "task", "decision-key", d.Host, record.ApprovalID, record.Digest, "approve", author)
				if err := g.apply(ctx, "task", ev); err != nil {
					t.Fatal(err)
				}
				if _, decided := ask.LoadDecision(record.ApprovalID); decided != (author == "owner") {
					t.Fatalf("%s: decided=%t", author, decided)
				}
			}
			if verb == "delegate" {
				_, err := ask.Decide(record.ApprovalID, ask.Decision{Verdict: ask.VerdictAllow, By: "owner"}, ask.DecideOpts{Via: ask.ViaHuman, Token: record.Digest})
				if err != nil {
					t.Fatal(err)
				}
			}
			g.wg.Wait()
			if runs != 1 {
				t.Fatalf("execute calls = %d", runs)
			}
		})
	}
}

// A plain run on the pull route executes through bashy's gateway gate, and
// an approved one carries the plan digest it was approved for.
func TestGatewayPlainRunGoesThroughGate(t *testing.T) {
	d := gatewayDirective{Verb: "run", TaskID: "task", IdempotencyKey: "key", Caller: "owner"}
	d.Args.Argv = []string{"cp", "a", "b"}
	got := strings.Join(gatewayGateArgv("run", d), " ")
	if got != "bashy gateway run --task task --key key --caller owner -- cp a b" {
		t.Fatalf("argv = %q", got)
	}
	d.planDigest = "abc"
	got = strings.Join(gatewayGateArgv("run", d), " ")
	if got != "bashy gateway run --task task --key key --caller owner --approved-plan abc -- cp a b" {
		t.Fatalf("approved argv = %q", got)
	}
	d.Args.Tool = "shape_show"
	if gatewayPlainRun(d) {
		t.Fatal("a typed tool run keeps its own gate")
	}
}

func TestGatewayResultPostContinues(t *testing.T) {
	for _, mode := range []string{"poll", "drain"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("BASHY_GATEWAY_RESULT_BYTES", "256")
			ctx := context.Background()
			next := drainReq("next", "second", "ls")
			next.Event = stampedEvent(t, next.Event, "owner@example.test")
			c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{eventsByCursor: map[string]EventsResponse{"": {Events: []Event{next.Event}}}}, tasks: []TaskSummary{{ID: "next"}}, failTask: "stuck"}
			g := newOwnerGatewayTestConductor(c, t.TempDir())
			g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
				return strings.Repeat("界", 300), 0, true
			}
			if err := g.apply(ctx, "stuck", drainReq("stuck", "first", "ls").Event); err != nil {
				t.Fatal(err)
			}
			g.wg.Wait()
			if mode == "poll" {
				if err := g.poll(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				stub := &drainFetchStub{batches: [][]outpostGatewayRequest{{next}}}
				if _, err := drainGatewayRequests(ctx, DrainOptions{}, g, stub.fetch); err != nil {
					t.Fatal(err)
				}
			}
			g.wg.Wait()
			r, err := readGatewayRecord(gatewayRecordPath(g.dir, "first"))
			if err != nil || r.ResultSent || r.Result == nil {
				t.Fatalf("pending result: %+v %v", r, err)
			}
			for _, ev := range c.snapshot() {
				if ev.Kind != "result" {
					continue
				}
				var result gatewayResult
				if err := json.Unmarshal(ev.Detail, &result); err != nil {
					t.Fatal(err)
				}
				if len(result.Text) > 256 || !strings.HasPrefix(result.Text, "界") || strings.ContainsRune(result.Text, utf8.RuneError) || !strings.Contains(result.Text, "\nOutput trimmed.") || !strings.Contains(result.Text, "--column doing --brief") {
					t.Fatalf("result %q", result.Text)
				}
				return
			}
			t.Fatal("next result missing")
		})
	}
}

func TestGatewayResultDefaultLimit(t *testing.T) {
	t.Setenv("BASHY_GATEWAY_RESULT_BYTES", "")
	exact := strings.Repeat("a", 60000)
	if gatewayResultText(exact) != exact {
		t.Fatal("changed exact fit")
	}
	if got := gatewayResultText(exact + "a"); len(got) != 60000 || !strings.HasSuffix(got, "pushed view.") {
		t.Fatalf("trimmed length %d", len(got))
	}
}

func gatewaySayEvent(t *testing.T, id, task, key, text string) Event {
	t.Helper()
	d := gatewayDirective{Verb: "say", TaskID: task, IdempotencyKey: key, Host: sessionHostName()}
	d.Args.Text = text
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return Event{ID: id, Kind: "directive", Detail: b}
}

type gatewaySayAck struct {
	Delivered bool   `json:"delivered"`
	Kept      bool   `json:"kept"`
	Reason    string `json:"reason"`
	Fix       string `json:"fix"`
}

func lastGatewayAck(t *testing.T, c *gatewayTestClient) gatewaySayAck {
	t.Helper()
	evs := c.snapshot()
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == "ack" {
			var a gatewaySayAck
			if err := json.Unmarshal(evs[i].Detail, &a); err != nil {
				t.Fatal(err)
			}
			return a
		}
	}
	t.Fatal("no ack")
	return gatewaySayAck{}
}

// A say to a running delegated worker is never dropped: it is kept on the
// task, the ack says it was not delivered and names the fix, and the result
// carries it ahead of the worker's answer (058aa616).
func TestGatewaySayWhileRunningIsKeptAndReturned(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	release := make(chan struct{})
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
		<-release
		return "worker says done", 0, false
	}
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "1", "task", "key", "delegate")); err != nil {
		t.Fatal(err)
	}
	waitGatewayState(t, g, "key", "running")
	if err := g.apply(context.Background(), "task", gatewaySayEvent(t, "2", "task", "key", "use the staging branch")); err != nil {
		t.Fatal(err)
	}
	ack := lastGatewayAck(t, c)
	if ack.Delivered || !ack.Kept || ack.Reason == "" || !strings.Contains(ack.Fix, "cancel") {
		t.Fatalf("ack = %+v", ack)
	}
	close(release)
	waitGatewayState(t, g, "key", "done")
	g.wg.Wait()
	var text string
	for _, ev := range c.snapshot() {
		if ev.Kind == "result" {
			var r gatewayResult
			if err := json.Unmarshal(ev.Detail, &r); err != nil {
				t.Fatal(err)
			}
			text = r.Text
		}
	}
	if !strings.HasPrefix(text, "Not read by the worker") || !strings.Contains(text, "- use the staging branch") || !strings.HasSuffix(text, "worker says done") {
		t.Fatalf("result text = %q", text)
	}
}

// A say with nowhere to go (no task, an ended task, empty text) is refused
// in the ack with its reason and fix, and changes nothing.
func TestGatewaySayWithNowhereToGoSaysWhy(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	g := newOwnerGatewayTestConductor(c, t.TempDir())
	if err := g.apply(context.Background(), "task", gatewaySayEvent(t, "1", "task", "missing", "hello")); err != nil {
		t.Fatal(err)
	}
	if a := lastGatewayAck(t, c); a.Delivered || a.Kept || !strings.Contains(a.Reason, "no task") || a.Fix == "" {
		t.Fatalf("unknown task ack = %+v", a)
	}
	if _, err := os.Stat(gatewayRecordPath(g.dir, "missing")); !os.IsNotExist(err) {
		t.Fatalf("say created a task record: %v", err)
	}
	g.execute = func(context.Context, gatewayDirective) (string, int, bool) { return "done", 0, true }
	if err := g.apply(context.Background(), "task", gatewayEvent(t, "2", "task", "key", "delegate")); err != nil {
		t.Fatal(err)
	}
	waitGatewayState(t, g, "key", "done")
	g.wg.Wait()
	if err := g.apply(context.Background(), "task", gatewaySayEvent(t, "3", "task", "key", "too late")); err != nil {
		t.Fatal(err)
	}
	if a := lastGatewayAck(t, c); a.Kept || !strings.Contains(a.Reason, "already ended") || a.Fix == "" {
		t.Fatalf("ended task ack = %+v", a)
	}
	if r, _ := readGatewayRecord(gatewayRecordPath(g.dir, "key")); len(r.Steers) != 0 || r.Result.Text != "done" {
		t.Fatalf("ended task changed: %+v", r)
	}
	if err := g.apply(context.Background(), "task", gatewaySayEvent(t, "4", "task", "key", "  ")); err != nil {
		t.Fatal(err)
	}
	if a := lastGatewayAck(t, c); a.Kept || !strings.Contains(a.Reason, "empty") {
		t.Fatalf("empty say ack = %+v", a)
	}
}

// slowResultClient takes its time over a result, as a hub far away does.
type slowResultClient struct{ *gatewayTestClient }

func (c slowResultClient) AppendEvent(ctx context.Context, id string, req AppendEventReq) (Event, error) {
	if req.Kind == "result" {
		time.Sleep(100 * time.Millisecond)
	}
	return c.gatewayTestClient.AppendEvent(ctx, id, req)
}

// The manager loop and outpost's pick-up are two processes over one outbox:
// an outcome is posted by one of them, once.
func TestGatewayResultIsPostedOnceByTwoConductors(t *testing.T) {
	c := &gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}
	dir := t.TempDir()
	first, second := newOwnerGatewayTestConductor(slowResultClient{c}, dir), newOwnerGatewayTestConductor(slowResultClient{c}, dir)
	path := gatewayRecordPath(dir, "key")
	if _, _, err := claimGatewayTaskRoute(dir, "key", "task", gatewayTaskRecord{TaskID: "task", State: "failed",
		Reason: "gateway-refused", Result: &gatewayResult{Text: "refused", Exit: 126, Verified: true}}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, g := range []*gatewayConductor{first, second} {
		wg.Go(func() {
			if err := g.flushOutbox(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	posted := map[string]int{}
	for _, ev := range c.snapshot() {
		posted[ev.Kind]++
	}
	if posted["result"] != 1 || posted["state"] != 1 {
		t.Errorf("posted %v, want one result and one state", posted)
	}
	if r, err := readGatewayRecord(path); err != nil || !r.ResultSent || !r.TerminalStateSent {
		t.Errorf("record after the posts: %+v %v", r, err)
	}
}

func TestGitReadDirective(t *testing.T) {
	d := gatewayDirective{Verb: "run"}
	d.Args.Argv = []string{"git", "log"}
	_, gated, err := gatewayRunEffects(d)
	if err != nil || !gatewayHasEffect(gated, atlas.EffCred) {
		t.Fatalf("gated %v, error %v", gated, err)
	}
}

func TestGatewayPullRecord(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	isolateGateway(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "bashy"), []byte("#!/bin/sh\n/bin/cat\n"), 0700); err != nil {
		t.Fatal(err)
	}
	const owner = "owner@example.test"
	for _, tc := range []struct {
		key                      string
		admittedOwner, authentic bool
	}{
		{"owner", true, true}, {"member", false, true}, {"ordinary", true, false},
	} {
		d := gatewayDirective{Verb: "run", Host: sessionHostName(), IdempotencyKey: tc.key, Caller: "ignored"}
		d.TaskID = uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:task:"+owner+":"+tc.key)).String()
		d.Args.Argv = []string{"sprint", "show", "1"}
		d.Args.Client = "Dots"
		data, _ := json.Marshal(d)
		ev := Event{Author: owner, Kind: "directive", Detail: data, ID: uuid.NewString()}
		if tc.authentic {
			ev.ID = uuid.NewSHA1(uuid.NameSpaceURL, []byte("cloudbox:mcp:directive:"+owner+":"+tc.key)).String()
		}
		g := newOwnerGatewayTestConductor(&gatewayTestClient{directiveMockSessionClient: &directiveMockSessionClient{}}, dir)
		g.admission = func(context.Context, string, string) (bool, bool) { return true, tc.admittedOwner }
		g.plan = func(context.Context, gatewayDirective) (gatewayPlanInfo, string, int) {
			return gatewayPlanInfo{Group: "audit"}, "", 0
		}
		g.workdir = dir
		if err := g.apply(t.Context(), d.TaskID, ev); err != nil {
			t.Fatal(err)
		}
		g.wg.Wait()
		r, err := readGatewayRecord(gatewayRecordPath(dir, tc.key))
		if err != nil || r.Result == nil || r.Result.Exit != 0 {
			t.Fatalf("%+v %v", r, err)
		}
		if tc.admittedOwner && tc.authentic {
			var got struct{ Owner, Client string }
			if json.Unmarshal([]byte(r.Result.Text), &got) != nil || got.Owner != owner || got.Client != "Dots" {
				t.Errorf("missing owner or label: %q", r.Result.Text)
			}
		} else if r.Result.Text != "" {
			t.Errorf("%s unexpectedly sent a record", tc.key)
		}
	}
}
