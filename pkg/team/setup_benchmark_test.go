package team

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/qiangli/yoke/pkg/capability"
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
	if !ok || seat.Member != "solo" || !strings.Contains(seat.Reason, "steer") {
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
	if gotAgent != "solo" || len(gotPacks) != 1 || gotPacks[0] != "steer" {
		t.Fatalf("expected the fake runner to be called with solo and exactly [steer], got %q %v", gotAgent, gotPacks)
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

func TestBenchmarkHistoryComparableAndIncomplete(t *testing.T) {
	fixture(t)
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	records := []capability.RunRecord{
		{Agent: "tool:model", Source: capability.SourceEval, BenchPack: "steer", BenchProtocol: "agent-bench-certify-v1", BenchK: 1, TokensIn: 100, TokensOut: 20, WallMS: 2000, CostMicro: 300000, CostUSDVerified: true},
		{Agent: "tool:model", Source: capability.SourceEval, BenchPack: "steer", BenchProtocol: "agent-bench-certify-v1", BenchK: 1, TokensIn: 150, TokensOut: 50, WallMS: 1000, CostMicro: 900000},
		{Agent: "other:model", Source: capability.SourceEval, BenchPack: "steer", BenchProtocol: "agent-bench-certify-v1", BenchK: 1, TokensIn: 9999, WallMS: 9999},
		{Agent: "tool:model", Source: capability.SourceEval, TokensIn: 9999, WallMS: 9999},
	}
	for _, r := range records {
		if err := capability.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	c, err := benchmarkHistoryCost("tool:model", []string{"steer"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Tokens == nil || *c.Tokens != 200 || c.Duration != "2s" || c.Money == nil || *c.Money != 0.3 || !strings.Contains(c.MoneyBasis, "verified USD") {
		t.Fatalf("unexpected cost: %+v", c)
	}
	c, err = benchmarkHistoryCost("tool:model", []string{"steer", "l1"})
	if err != nil || c.Tokens != nil || c.Money != nil || c.Duration != "" {
		t.Fatalf("incomplete history: %+v %v", c, err)
	}
}

func TestBenchmarkCommandTreeAndJSONWithFakeExecutable(t *testing.T) {
	fixture(t)
	fakeSetupPerson(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", band: 3, bandSource: "declared", active: true}})
	cert, _, err := capability.NewLeaderboardCmd().Find([]string{"certify"})
	if err != nil || cert.Name() != "certify" {
		t.Fatalf("certify command: %v", err)
	}
	if err := cert.Flags().Parse([]string{"--agent", "solo", "--packs", "steer"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ pack, want string }{{"floor", "unsupported pack"}, {"steer", "agent-bench checkout absent"}} {
		cmd := capability.NewLeaderboardCmd()
		cmd.SetArgs([]string{"certify", "--agent", "solo", "--packs", tc.pack, "--bench", filepath.Join(t.TempDir(), "missing"), "--dry-run"})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("pack %s: %v", tc.pack, err)
		}
	}
	dir := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = leaderboard ] && [ \"$2\" = certify ] && [ \"$3\" = --agent ] && [ \"$4\" = solo ] && [ \"$5\" = --packs ] && [ \"$6\" = steer ] || exit 42\necho runner-output\n"
	if err := os.WriteFile(filepath.Join(dir, "bashy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	preview, err := PreviewSetupBenchmark("solo")
	if err != nil {
		t.Fatal(err)
	}
	out, err := invoke("--json", "setup", "--benchmark", "solo", "--apply", "--plan-id", preview.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	var rec SetupRecord
	if err = json.Unmarshal([]byte(out), &rec); err != nil || rec.Status != StatusApplied {
		t.Fatalf("invalid JSON %q: %v", out, err)
	}
}

func TestBenchmarkDurationProducedByConfirmedExecution(t *testing.T) {
	fixture(t)
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	fakeSetupPerson(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", active: true}})
	old := runBenchmarkCertify
	runBenchmarkCertify = func(string, []string) error { return nil }
	t.Cleanup(func() { runBenchmarkCertify = old })
	preview, err := PreviewSetupBenchmark("solo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(benchmarkDurationPath()); !os.IsNotExist(err) {
		t.Fatalf("preview wrote history: %v", err)
	}
	if _, err := ApplySetupBenchmark("solo", preview.PlanID); err != nil {
		t.Fatal(err)
	}
	records, err := readBenchmarkDurations()
	if err != nil || len(records) != 1 || records[0].Binding != "fakecli:solo-model" || records[0].Pack != "steer" || records[0].Protocol != "agent-bench-certify-v1" || records[0].K != 1 || records[0].WallMS < 1 {
		t.Fatalf("record: %+v %v", records, err)
	}
	next, err := PreviewSetupBenchmark("solo")
	if err != nil || next.Cost.Duration == "" || next.Cost.Tokens != nil || next.Cost.Money != nil {
		t.Fatalf("history: %+v %v", next.Cost, err)
	}
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", active: false}})
	changed, err := PreviewSetupBenchmark("solo")
	if err != nil || changed.Cost.Duration != "" {
		t.Fatalf("changed binding: %+v %v", changed.Cost, err)
	}
}

func TestBenchmarkHistoryFailureAfterExecutionIsWarning(t *testing.T) {
	fixture(t)
	fakeSetupPerson(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", active: true}})
	oldRun, oldRecord := runBenchmarkCertify, recordBenchmarkDuration
	t.Cleanup(func() { runBenchmarkCertify, recordBenchmarkDuration = oldRun, oldRecord })
	runBenchmarkCertify = func(string, []string) error { return nil }
	recordBenchmarkDuration = func(benchmarkDurationRecord) error { return fmt.Errorf("disk error") }
	preview, err := PreviewSetupBenchmark("solo")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ApplySetupBenchmark("solo", preview.PlanID)
	if err != nil || rec.Status != StatusApplied || !warningContains(rec, "benchmark completed, but duration history") {
		t.Fatalf("result: %+v %v", rec, err)
	}
}
