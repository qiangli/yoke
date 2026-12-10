// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	shapecore "github.com/qiangli/yoke/pkg/shape"
	shape "github.com/qiangli/yoke/pkg/shape/state"
)

// stubRepairGate makes every candidate an app with a contract whose run
// returns reason.
func stubRepairGate(t *testing.T, reason string) {
	t.Helper()
	old := repairGate
	repairGate = func(context.Context, string) (string, bool) { return reason, true }
	t.Cleanup(func() { repairGate = old })
}

func observeRepair(t *testing.T, app *shapedApp, incidents *incidentStore, base string) Incident {
	t.Helper()
	in, start, err := incidents.Observe(Incident{App: "notes", Kind: IncidentAPI, Path: "api/list", Status: 500, Message: "unit list failed", Evidence: "exit 1", BaseRev: base}, time.Now())
	if err != nil || !start {
		t.Fatalf("observe: %v %v", start, err)
	}
	app.repairIncident(context.Background(), "device:alice", in.ID)
	got, err := incidents.Get(in.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A contract-bearing app's passing repair waits for the owner: nothing is
// activated, the candidate is kept for review, and one decision is raised.
func TestRepairWithContractWaitsForTheOwner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses /bin/sh")
	}
	app, incidents, _, base := repairFixture(t, "fix")
	isolateNeedsStore(t)
	t.Setenv("BASHY_AGENT", "")
	stubRepairGate(t, "")
	got := observeRepair(t, app, incidents, base)
	if string(got.State) != "refused" || len(got.Attempts) != 1 || got.Attempts[0].Reason != repairWaitingReason {
		t.Fatalf("incident: %+v", got)
	}
	alice, _ := shape.OpenAt(app.opts.Home, "notes", "device:alice")
	if as, _ := alice.Read(); as.ActiveRevision != base {
		t.Fatalf("activated without the owner: %+v", as)
	}
	c, _, err := app.loadCandidate("device:alice", got.Attempts[0].Candidate)
	if err != nil || c.Kind != candKindRequest || c.Status != candReady {
		t.Fatalf("review candidate: %+v %v", c, err)
	}
	reqs, _ := ask.List()
	key := "app:notes/repair-" + c.ID
	found := false
	for _, r := range reqs {
		if r.Approval != nil && r.Approval.Need != nil && r.Approval.Need.Key == key {
			found = r.Approval.Need.Recommend == "apply" && strings.Contains(r.Approval.Need.Title, "passed the app's contract")
		}
	}
	if !found {
		t.Fatalf("no owner decision %s among %d requests", key, len(reqs))
	}
}

// A repair that fails the app's contract is a failed attempt, retried with
// the reason, and never activated.
func TestRepairFailingTheContractIsAFailedAttempt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses /bin/sh")
	}
	app, incidents, delegate, base := repairFixture(t, "fix")
	stubRepairGate(t, "contract: FAIL C-03 exit 1 != expected 0")
	got := observeRepair(t, app, incidents, base)
	if string(got.State) != "failed" || len(got.Attempts) != 2 || !strings.Contains(got.Attempts[0].Reason, "contract: FAIL C-03") {
		t.Fatalf("incident: %+v", got)
	}
	if len(delegate.tasks) != 2 || !strings.Contains(delegate.tasks[1], "contract: FAIL C-03") {
		t.Fatalf("retry brief lacks the contract failure: %v", delegate.tasks)
	}
}

// With the owner's autonomy set to auto, a passing repair activates.
func TestRepairWithContractActivatesUnderAuto(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses /bin/sh")
	}
	app, incidents, _, base := repairFixture(t, "fix")
	stubRepairGate(t, "")
	if err := shape.WriteAutonomy(app.opts.Home, shape.AutonomyLevel{App: "notes", User: "device:alice", Level: shapecore.LevelAuto}); err != nil {
		t.Fatal(err)
	}
	got := observeRepair(t, app, incidents, base)
	if string(got.State) != "activated" {
		t.Fatalf("incident: %+v", got)
	}
}
