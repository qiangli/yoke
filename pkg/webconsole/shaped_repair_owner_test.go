// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	shapecore "github.com/qiangli/yoke/pkg/shape"
	shape "github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/shape/verify"
)

func stubRepairGate(t *testing.T, g repairGateResult) {
	t.Helper()
	old := repairGate
	repairGate = func(context.Context, verify.Runner, string, string) repairGateResult { return g }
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

func repairDecisions(t *testing.T) []ask.Request {
	t.Helper()
	reqs, _ := ask.List()
	var out []ask.Request
	for _, r := range reqs {
		if r.Approval != nil && r.Approval.Need != nil && strings.HasPrefix(r.Approval.Need.Key, "app:notes/repair:") {
			out = append(out, r)
		}
	}
	return out
}

func skipOnWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses /bin/sh")
	}
}

// A passing repair of a contract-bearing app waits for the owner: nothing is
// activated, the candidate is kept for review, one decision is raised, and a
// recurrence of the same error does not raise a second one.
func TestRepairWithContractWaitsForTheOwner(t *testing.T) {
	skipOnWindows(t)
	app, incidents, _, base := repairFixture(t, "fix")
	optIn(t, app)
	isolateNeedsStore(t)
	t.Setenv("BASHY_AGENT", "")
	stubRepairGate(t, repairGateResult{contract: true})
	got := observeRepair(t, app, incidents, base)
	if string(got.State) != "refused" || len(got.Attempts) != 1 || !isRepairWaiting(got.Attempts[0].Reason) {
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
	ds := repairDecisions(t)
	if len(ds) != 1 || ds[0].Approval.Need.Recommend != "apply" || !strings.Contains(ds[0].Approval.Need.Title, "passed the app's contract") {
		t.Fatalf("owner decisions: %+v", ds)
	}
	observeRepair(t, app, incidents, base)
	if ds := repairDecisions(t); len(ds) != 1 {
		t.Fatalf("a recurrence raised another decision: %d", len(ds))
	}
}

// A repair that fails the base contract is a failed attempt, retried with
// the reason, and never activated.
func TestRepairFailingTheContractIsAFailedAttempt(t *testing.T) {
	skipOnWindows(t)
	app, incidents, delegate, base := repairFixture(t, "fix")
	optIn(t, app)
	stubRepairGate(t, repairGateResult{contract: true, fail: "contract: FAIL C-03 exit 1 != expected 0"})
	got := observeRepair(t, app, incidents, base)
	if string(got.State) != "failed" || len(got.Attempts) != 2 || !strings.Contains(got.Attempts[0].Reason, "contract: FAIL C-03") {
		t.Fatalf("incident: %+v", got)
	}
	if len(delegate.tasks) != 2 || !strings.Contains(delegate.tasks[1], "contract: FAIL C-03") {
		t.Fatalf("retry brief lacks the contract failure: %v", delegate.tasks)
	}
}

// With the owner's autonomy at auto a passing repair activates; a gate that
// could not judge the candidate still holds it for the owner.
func TestRepairWithContractUnderAuto(t *testing.T) {
	skipOnWindows(t)
	for _, tc := range []struct {
		gate repairGateResult
		want string
	}{{repairGateResult{contract: true}, "activated"}, {repairGateResult{contract: true, hold: "no contained runner to judge the contract"}, "refused"}} {
		app, incidents, _, base := repairFixture(t, "fix")
		optIn(t, app)
		isolateNeedsStore(t)
		t.Setenv("BASHY_AGENT", "")
		stubRepairGate(t, tc.gate)
		if err := shape.WriteAutonomy(app.opts.Home, shape.AutonomyLevel{App: "notes", User: "device:alice", Level: shapecore.LevelAuto}); err != nil {
			t.Fatal(err)
		}
		if got := observeRepair(t, app, incidents, base); string(got.State) != tc.want {
			t.Fatalf("gate %+v: incident %+v", tc.gate, got)
		}
	}
}

// The real gate: no contract means the app keeps the old behaviour; a
// candidate that edits its own spec is held; with no contained runner the
// candidate is held, not failed.
func TestRepairGateJudgesWithTheBaseContract(t *testing.T) {
	write := func(root, rel, body string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	base, work := t.TempDir(), t.TempDir()
	if g := repairGate(context.Background(), nil, base, work); g.contract {
		t.Fatalf("no contract: %+v", g)
	}
	write(base, repairContract, "### C-01\n")
	write(work, repairContract, "### C-01\n")
	if g := repairGate(context.Background(), nil, base, work); !g.contract || g.fail != "" || !strings.Contains(g.hold, "no contained runner") {
		t.Fatalf("no runner: %+v", g)
	}
	write(work, repairContract, "### C-01\nweakened\n")
	if g := repairGate(context.Background(), nil, base, work); !strings.Contains(g.hold, "changes the app's spec") {
		t.Fatalf("spec edit: %+v", g)
	}
}
