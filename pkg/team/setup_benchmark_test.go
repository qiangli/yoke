package team

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
)

func TestSetupBenchmarkPreviewWarnsUncalibratedPacksAndCostNotKnown(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", band: 3, bandSource: "declared", active: true}})

	rec, err := PreviewSetupBenchmark("solo")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Cost == nil || rec.Cost.TokensBasis != "not_known" || rec.Cost.MoneyBasis != "not_known" || rec.Cost.DurationBasis != "not_known" {
		t.Fatalf("expected a not_known cost basis with no ledger history: %+v", rec.Cost)
	}
	for _, p := range DefaultCalibration {
		if !p.Calibrated && !warningContains(rec, "pack "+p.Pack+" is not calibrated") {
			t.Fatalf("expected a warning naming uncalibrated pack %q, got: %v", p.Pack, rec.Warnings)
		}
	}
	if warningContains(rec, "pack steer is not calibrated") || warningContains(rec, "pack floor is not calibrated") {
		t.Fatal("floor and steer are calibrated and must not be warned about")
	}
	seat, ok := seatFor(rec, "benchmark")
	if !ok || seat.Member != "solo" || !strings.Contains(seat.Reason, "floor") || !strings.Contains(seat.Reason, "steer") {
		t.Fatalf("benchmark seat should name the calibrated floor and steer packs: %+v", seat)
	}
}

func TestSetupBenchmarkUnknownAgentRefused(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, nil)
	if _, err := PreviewSetupBenchmark("nobody"); err == nil {
		t.Fatal("expected a refusal for an unknown agent")
	}
}

func TestSetupBenchmarkApplyRefusesWithoutCalibratedPacks(t *testing.T) {
	fakeSetupPerson(t)
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", band: 3, bandSource: "declared", active: true}})
	prev := CalibrationLookup
	CalibrationLookup = func() ([]PackCalibration, string, error) {
		return []PackCalibration{{Pack: "l1", Calibrated: false, Note: "needs calibration"}}, "test table", nil
	}
	t.Cleanup(func() { CalibrationLookup = prev })

	preview, err := PreviewSetupBenchmark("solo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplySetupBenchmark("solo", preview.PlanID); err == nil || !strings.Contains(err.Error(), "no calibrated pack") {
		t.Fatalf("expected a refusal naming the missing calibrated pack, got: %v", err)
	}
}

func TestSetupBenchmarkApplyRunsOnlyCalibratedPacksViaFakeRunner(t *testing.T) {
	fakeSetupPerson(t)
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", band: 3, bandSource: "declared", active: true}})
	var gotAgent string
	var gotPacks []string
	prevRun := runBenchmarkCertify
	runBenchmarkCertify = func(agent string, packs []string) error {
		gotAgent, gotPacks = agent, packs
		return nil
	}
	t.Cleanup(func() { runBenchmarkCertify = prevRun })

	preview, err := PreviewSetupBenchmark("solo")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ApplySetupBenchmark("solo", preview.PlanID)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if rec.Status != StatusApplied {
		t.Fatalf("expected an applied status, got %q", rec.Status)
	}
	if gotAgent != "solo" || len(gotPacks) != 2 || gotPacks[0] != "floor" || gotPacks[1] != "steer" {
		t.Fatalf("expected the fake runner to be called with solo and exactly [floor steer], got %q %v", gotAgent, gotPacks)
	}
}

func TestSetupBenchmarkApplyStalePlanIDRefused(t *testing.T) {
	fakeSetupPerson(t)
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", band: 3, bandSource: "declared", active: true}})
	called := false
	prevRun := runBenchmarkCertify
	runBenchmarkCertify = func(agent string, packs []string) error { called = true; return nil }
	t.Cleanup(func() { runBenchmarkCertify = prevRun })

	if _, err := ApplySetupBenchmark("solo", "plan-0000000000000000"); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("expected a stale-plan refusal, got: %v", err)
	}
	if called {
		t.Fatal("a stale plan must never reach the runner — never a paid or real run on refusal")
	}
}

func fakeSetupPerson(t *testing.T) {
	t.Helper()
	old, oldMCP := setupProveCaller, setupMCPAncestor
	setupProveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Person: true}, nil }
	setupMCPAncestor = func() bool { return false }
	t.Cleanup(func() { setupProveCaller, setupMCPAncestor = old, oldMCP })
}

func TestSetupBenchmarkDeniesUnverifiedWithoutRunner(t *testing.T) {
	fixture(t)
	fakeSetupPerson(t)
	setupProveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Tool: "agent"}, nil }
	called := false
	old := runBenchmarkCertify
	runBenchmarkCertify = func(string, []string) error { called = true; return nil }
	t.Cleanup(func() { runBenchmarkCertify = old })
	if _, err := ApplySetupBenchmark("solo", "plan"); err == nil || called {
		t.Fatal("unverified caller reached benchmark")
	}
	setupProveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Person: true}, nil }
	setupMCPAncestor = func() bool { return true }
	if _, err := ApplySetupBenchmark("solo", "plan"); err == nil || called {
		t.Fatal("MCP request reached benchmark")
	}
}

func TestSetupBenchmarkBindsCostPacksAndQueriesOnce(t *testing.T) {
	fakeSetupPerson(t)
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", band: 3, bandSource: "declared", active: true}})
	oldC, oldCost, oldRun := CalibrationLookup, BenchmarkCostLookup, runBenchmarkCertify
	t.Cleanup(func() { CalibrationLookup, BenchmarkCostLookup, runBenchmarkCertify = oldC, oldCost, oldRun })
	calls, price, pack, ran := 0, int64(1), "steer", false
	CalibrationLookup = func() ([]PackCalibration, string, error) {
		calls++
		return []PackCalibration{{Pack: pack, Calibrated: true}}, "test", nil
	}
	BenchmarkCostLookup = func(string, []string) (SetupCost, error) { return SetupCost{Tokens: &price}, nil }
	runBenchmarkCertify = func(string, []string) error { ran = true; return nil }
	preview, err := PreviewSetupBenchmark("solo")
	if err != nil {
		t.Fatal(err)
	}
	price++
	if _, err := ApplySetupBenchmark("solo", preview.PlanID); err == nil || ran {
		t.Fatal("changed cost accepted")
	}
	price--
	pack = "floor"
	if _, err := ApplySetupBenchmark("solo", preview.PlanID); err == nil || ran {
		t.Fatal("changed packs accepted")
	}
	pack = "steer"
	calls = 0
	if _, err := ApplySetupBenchmark("solo", preview.PlanID); err != nil || !ran || calls != 1 {
		t.Fatalf("apply: %v, ran %v, lookups %d", err, ran, calls)
	}
}
