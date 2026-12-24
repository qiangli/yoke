package weave

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGatewaySandboxOrdinaryApprovalFlow is the composite S898.7 sandbox row
// (story 3dcc085216c6): one stand-in assistant ("owner"), a stand-in hub
// serving real host grants, two outposts (this host and "outpost-b"), and no
// satellite. It exercises the ordinary approval path and verifies that
// non-owner, forged/unconfirmed, changed-plan (digest mismatch),
// wrong-outpost, and replayed approvals are refused with no extra effect.
func TestGatewaySandboxOrdinaryApprovalFlow(t *testing.T) {
	const (
		taskID      = "s898-7-task"
		owner       = "owner"
		stranger    = "stranger"
		otherHost   = "outpost-b"
		approvalKey = "s898-7-key"
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/hosts/self/grants" || r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "invalid grant request", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{"owner":"owner","members":[{"email":"owner","circle":"team"}],"apps":{"bashy-mcp":[{"circles":["team"]}]}}`)
	}))
	defer server.Close()

	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	outpostDir := filepath.Join(cfg, "outpost")
	if err := os.Mkdir(outpostDir, 0o700); err != nil {
		t.Fatal(err)
	}
	agentJSON := fmt.Sprintf(`{"attachments":[{"endpoint":%q,"token":"test-token"}]}`, server.URL)
	if err := os.WriteFile(filepath.Join(outpostDir, "agent.json"), []byte(agentJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	newFixture := func(t *testing.T, wait time.Duration) (*gatewayConductor, *gatewayTestClient, *int, string, string) {
		t.Helper()
		isolateGateway(t)
		gatewayApprovalWait = wait
		c := &gatewayTestClient{
			directiveMockSessionClient: &directiveMockSessionClient{},
			tasks:                      []TaskSummary{{ID: taskID, Owner: owner}},
		}
		g := newGatewayConductor(c, t.TempDir())
		g.plan = fakeGatewayPlan
		runs := 0
		g.execute = func(context.Context, gatewayDirective) (string, int, bool) {
			runs++
			return "continued", 0, true
		}
		runEv := gatewayEvent(t, "ev-run", taskID, approvalKey, "run")
		var d gatewayDirective
		if err := json.Unmarshal(runEv.Detail, &d); err != nil {
			t.Fatal(err)
		}
		d.Args.Argv = []string{"cp", "a", "b"}
		runEv.Detail, _ = json.Marshal(d)
		runEv.Author = owner
		if err := g.apply(context.Background(), taskID, runEv); err != nil {
			t.Fatal(err)
		}
		waitGatewayState(t, g, approvalKey, "needs-approval")
		record, err := readGatewayRecord(gatewayRecordPath(g.dir, approvalKey))
		if err != nil {
			t.Fatal(err)
		}
		approvalID, digest := record.ApprovalID, record.Digest
		if approvalID == "" || digest == "" {
			t.Fatal("approval event carries no binding")
		}
		return g, c, &runs, approvalID, digest
	}

	t.Run("happy_path_settles_once_and_continues", func(t *testing.T) {
		g, _, runs, approvalID, digest := newFixture(t, 5*time.Second)
		ev := gatewayApproveEvent(t, "ev-ok", taskID, approvalKey, sessionHostName(), approvalID, digest, "approve", owner)
		if err := g.apply(context.Background(), taskID, ev); err != nil {
			t.Fatalf("owner approval failed: %v", err)
		}
		g.wg.Wait()
		if *runs != 1 {
			t.Fatalf("execute calls = %d, want 1", *runs)
		}
		waitGatewayState(t, g, approvalKey, "done")
	})

	t.Run("non_owner_refused", func(t *testing.T) {
		g, _, runs, approvalID, digest := newFixture(t, 300*time.Millisecond)
		ev := gatewayApproveEvent(t, "ev-stranger", taskID, approvalKey, sessionHostName(), approvalID, digest, "approve", stranger)
		_ = g.apply(context.Background(), taskID, ev)
		g.wg.Wait()
		if *runs != 0 {
			t.Fatalf("non-owner executed %d times, want 0", *runs)
		}
		waitGatewayState(t, g, approvalKey, "cancelled")
	})

	t.Run("forged_unconfirmed_answer_refused", func(t *testing.T) {
		g, _, runs, approvalID, digest := newFixture(t, 300*time.Millisecond)
		ev := gatewayApproveEvent(t, "ev-forged", taskID, approvalKey, sessionHostName(), approvalID, digest, "approve", "")
		_ = g.apply(context.Background(), taskID, ev)
		g.wg.Wait()
		if *runs != 0 {
			t.Fatalf("forged/unconfirmed answer executed %d times, want 0", *runs)
		}
		waitGatewayState(t, g, approvalKey, "cancelled")
	})

	t.Run("changed_plan_digest_mismatch_refused", func(t *testing.T) {
		g, _, runs, approvalID, _ := newFixture(t, 300*time.Millisecond)
		ev := gatewayApproveEvent(t, "ev-stale", taskID, approvalKey, sessionHostName(), approvalID, strings.Repeat("0", 64), "approve", owner)
		_ = g.apply(context.Background(), taskID, ev)
		g.wg.Wait()
		if *runs != 0 {
			t.Fatalf("changed plan executed %d times, want 0", *runs)
		}
		waitGatewayState(t, g, approvalKey, "cancelled")
	})

	t.Run("wrong_outpost_refused", func(t *testing.T) {
		g, _, runs, approvalID, digest := newFixture(t, 300*time.Millisecond)
		ev := gatewayApproveEvent(t, "ev-wrong-host", taskID, approvalKey, otherHost, approvalID, digest, "approve", owner)
		_ = g.apply(context.Background(), taskID, ev)
		g.wg.Wait()
		if *runs != 0 {
			t.Fatalf("wrong outpost executed %d times, want 0", *runs)
		}
		waitGatewayState(t, g, approvalKey, "cancelled")
	})

	t.Run("replay_after_settle_executes_once", func(t *testing.T) {
		g, _, runs, approvalID, digest := newFixture(t, 5*time.Second)
		ev1 := gatewayApproveEvent(t, "ev-1", taskID, approvalKey, sessionHostName(), approvalID, digest, "approve", owner)
		if err := g.apply(context.Background(), taskID, ev1); err != nil {
			t.Fatalf("first approval failed: %v", err)
		}
		g.wg.Wait()
		waitGatewayState(t, g, approvalKey, "done")

		ev2 := gatewayApproveEvent(t, "ev-2", taskID, approvalKey, sessionHostName(), approvalID, digest, "approve", owner)
		_ = g.apply(context.Background(), taskID, ev2)
		g.wg.Wait()
		if *runs != 1 {
			t.Fatalf("replayed approval executed %d times, want 1", *runs)
		}
	})
}
