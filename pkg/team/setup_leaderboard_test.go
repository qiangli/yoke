package team

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

const leaderboardHeader = "vendor\tvendor_cli\tfleet_model\tcapability_area\tbenchmark\tvariant_or_subscore\tmetric\tscore\tagent_tool_or_harness\tsource_type\tsource_url\tdate\trelease\teffort\tauthors\tlicence_url\n"

func writeLeaderboardFile(t *testing.T, rows []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "board.tsv")
	body := leaderboardHeader + strings.Join(rows, "\n") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func row(vendor, model, area, bench, variant, metric, score, harness, sourceType, sourceURL, date string) string {
	licence := "https://creativecommons.org/licenses/by/4.0/"
	if strings.Contains(sourceURL, "epoch.ai") {
		sourceType = "epoch-internal"
		licence = "https://epoch.ai/benchmarks"
		sourceURL = "https://epoch.ai/benchmarks/results"
	}
	if metric == "pass_rate" {
		metric = "pass_rate %"
	}
	return strings.Join([]string{vendor, vendor, model, area, bench, variant, metric, score, harness, sourceType, sourceURL, date, "release-1", "standard", "Test authors", licence}, "\t")
}

func setupModelsOnlyFixture(t *testing.T, models map[string]struct {
	Band   int
	Source string
}) {
	t.Helper()
	root := t.TempDir()
	for name, m := range models {
		body := "name: " + name + "\nkind: local\n"
		if m.Band > 0 {
			body += "band: " + itoa(m.Band) + "\nband_source: " + m.Source + "\n"
		}
		writeFile(t, filepath.Join(root, "models", name+".yaml"), body)
	}
	prev := setupFleetCatalog
	setupFleetCatalog = func(...fleet.Option) *fleet.Catalog {
		return fleet.New(fleet.WithRoot(root), fleet.WithoutCloudOverlay())
	}
	t.Cleanup(func() { setupFleetCatalog = prev })
}

func itoa(n int) string {
	digits := "0123456789"
	if n == 0 {
		return "0"
	}
	out := ""
	for n > 0 {
		out = string(digits[n%10]) + out
		n /= 10
	}
	return out
}

func TestSetupLeaderboardBracketsBetweenKnownReferences(t *testing.T) {
	fixture(t)
	setupModelsOnlyFixture(t, map[string]struct {
		Band   int
		Source string
	}{
		"known-l2": {2, fleet.BandDeclared},
		"known-l4": {4, fleet.BandDeclared},
	})
	path := writeLeaderboardFile(t, []string{
		row("acme", "known-l2", "coding", "livebench-coding", "main", "pass_rate", "40", "cli", "public", "https://livebench.ai/results", "2026-11-01"),
		row("acme", "known-l4", "coding", "livebench-coding", "main", "pass_rate", "80", "cli", "public", "https://livebench.ai/results", "2026-11-01"),
		row("acme", "mystery-model", "coding", "livebench-coding", "main", "pass_rate", "60", "cli", "public", "https://livebench.ai/results", "2026-11-01"),
	})

	rec, err := PreviewSetupLeaderboard(path)
	if err != nil {
		t.Fatal(err)
	}
	seat, ok := seatFor(rec, "leaderboard-estimate")
	if !ok || seat.Member != "mystery-model" || seat.Source != SourceEstimated || seat.Level == nil || *seat.Level != 2 {
		t.Fatalf("expected the lower bracket (L2) for a score between L2 and L4 references: %+v", seat)
	}
	foundBoardEvidence := false
	for _, e := range rec.Evidence {
		if e.Kind == "board" && e.Board == "LiveBench" && e.Link != "" && e.Date != "" && e.Licence != "" {
			foundBoardEvidence = true
		}
	}
	if !foundBoardEvidence {
		t.Fatalf("expected attributed board evidence (board, link, date, licence): %+v", rec.Evidence)
	}
}

func TestSetupLeaderboardBelowAllReferencesIsL1(t *testing.T) {
	fixture(t)
	setupModelsOnlyFixture(t, map[string]struct {
		Band   int
		Source string
	}{"known-l2": {2, fleet.BandDeclared}})
	path := writeLeaderboardFile(t, []string{
		row("acme", "known-l2", "coding", "livebench-coding", "main", "pass_rate", "40", "cli", "public", "https://livebench.ai/results", "2026-11-01"),
		row("acme", "weak-model", "coding", "livebench-coding", "main", "pass_rate", "5", "cli", "public", "https://livebench.ai/results", "2026-11-01"),
	})
	rec, err := PreviewSetupLeaderboard(path)
	if err != nil {
		t.Fatal(err)
	}
	seat, ok := seatFor(rec, "leaderboard-estimate")
	if !ok || seat.Level == nil || *seat.Level != 1 {
		t.Fatalf("a score below every known reference should estimate L1: %+v", seat)
	}
}

func TestSetupLeaderboardAboveAllReferencesWarnsIncomplete(t *testing.T) {
	fixture(t)
	setupModelsOnlyFixture(t, map[string]struct {
		Band   int
		Source string
	}{"known-l2": {2, fleet.BandDeclared}})
	path := writeLeaderboardFile(t, []string{
		row("acme", "known-l2", "coding", "livebench-coding", "main", "pass_rate", "40", "cli", "public", "https://livebench.ai/results", "2026-11-01"),
		row("acme", "strong-model", "coding", "livebench-coding", "main", "pass_rate", "99", "cli", "public", "https://livebench.ai/results", "2026-11-01"),
	})
	rec, err := PreviewSetupLeaderboard(path)
	if err != nil {
		t.Fatal(err)
	}
	seat, ok := seatFor(rec, "leaderboard-estimate")
	if !ok || seat.Level == nil || *seat.Level != 2 {
		t.Fatalf("above all references should floor at the top known reference (L2): %+v", seat)
	}
	if !warningContains(rec, "incomplete bracket") {
		t.Fatalf("expected an incomplete-bracket warning, got: %v", rec.Warnings)
	}
}

func TestSetupLeaderboardDisagreementAcrossBoardsTakesLower(t *testing.T) {
	fixture(t)
	setupModelsOnlyFixture(t, map[string]struct {
		Band   int
		Source string
	}{
		"known-l2": {2, fleet.BandDeclared},
		"known-l4": {4, fleet.BandDeclared},
	})
	path := writeLeaderboardFile(t, []string{
		// LiveBench: mystery-model brackets to L4 (above the L2 reference, no upper ref on this board).
		row("acme", "known-l2", "coding", "bench-a", "main", "pass_rate", "40", "cli", "public", "https://livebench.ai/results", "2026-11-01"),
		row("acme", "mystery-model", "coding", "bench-a", "main", "pass_rate", "95", "cli", "public", "https://livebench.ai/results", "2026-11-01"),
		// Epoch AI: mystery-model brackets to L2 (below the L4 reference).
		row("acme", "known-l4", "coding", "bench-b", "main", "pass_rate", "90", "cli", "public", "https://epoch.ai/results", "2026-11-02"),
		row("acme", "mystery-model", "coding", "bench-b", "main", "pass_rate", "50", "cli", "public", "https://epoch.ai/results", "2026-11-02"),
	})
	rec, err := PreviewSetupLeaderboard(path)
	if err != nil {
		t.Fatal(err)
	}
	// LiveBench brackets mystery-model above its only reference (L2, no
	// upper bound -> floors at L2). Epoch AI brackets it below its only
	// reference (L4, no lower bound -> L1 by the below-all-references
	// rule). The two boards disagree (L2 vs L1); the lower, L1, wins.
	seat, ok := seatFor(rec, "leaderboard-estimate")
	if !ok || seat.Level == nil || *seat.Level != 1 {
		t.Fatalf("disagreement between boards should take the lower level (L1): %+v", seat)
	}
	if !warningContains(rec, "disagree") {
		t.Fatalf("expected a boards-disagree warning, got: %v", rec.Warnings)
	}
}

func TestSetupLeaderboardRejectsUnclearedHost(t *testing.T) {
	fixture(t)
	setupModelsOnlyFixture(t, map[string]struct {
		Band   int
		Source string
	}{"known-l2": {2, fleet.BandDeclared}})
	path := writeLeaderboardFile(t, []string{
		row("acme", "mystery-model", "coding", "hf-open-llm", "main", "pass_rate", "60", "cli", "public", "https://huggingface.co/leaderboards/open", "2026-11-01"),
	})
	if _, err := PreviewSetupLeaderboard(path); err == nil || !strings.Contains(err.Error(), "not a cleared board") {
		t.Fatalf("expected a refusal naming the uncleared board, got: %v", err)
	}
}

func TestSetupLeaderboardRequiresAttribution(t *testing.T) {
	fixture(t)
	setupModelsOnlyFixture(t, map[string]struct {
		Band   int
		Source string
	}{"known-l2": {2, fleet.BandDeclared}})
	path := writeLeaderboardFile(t, []string{
		row("acme", "mystery-model", "coding", "livebench-coding", "main", "pass_rate", "60", "cli", "public", "", ""),
	})
	if _, err := PreviewSetupLeaderboard(path); err == nil || !strings.Contains(err.Error(), "attribution") {
		t.Fatalf("expected a refusal demanding attribution, got: %v", err)
	}
}

func TestSetupLeaderboardNeverReplacesKnownModel(t *testing.T) {
	fixture(t)
	setupModelsOnlyFixture(t, map[string]struct {
		Band   int
		Source string
	}{"known-l2": {2, fleet.BandDeclared}})
	path := writeLeaderboardFile(t, []string{
		row("acme", "known-l2", "coding", "livebench-coding", "main", "pass_rate", "60", "cli", "public", "https://livebench.ai/results", "2026-11-01"),
	})
	rec, err := PreviewSetupLeaderboard(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Seats) != 0 {
		t.Fatalf("a file with only an already-known model should propose no estimate: %+v", rec.Seats)
	}
	if !warningContains(rec, "never replaces a measurement") {
		t.Fatalf("expected a warning that an estimate never replaces a measurement, got: %v", rec.Warnings)
	}
}

func TestLeaderboardRefusalsAndComparability(t *testing.T) {
	fixture(t)
	setupModelsOnlyFixture(t, map[string]struct {
		Band   int
		Source string
	}{"known": {2, fleet.BandDeclared}, "operator": {5, fleet.BandOperator}})
	base := row("acme", "target", "coding", "bench", "main", "pass_rate", "60", "cli", "public", "https://livebench.ai/results", "2026-11-01")
	for _, bad := range []string{
		strings.Replace(base, "https://livebench.ai/results", "https://github.com/unrelated/project", 1),
		strings.Replace(base, "https://livebench.ai/results", "http://livebench.ai/results", 1),
		strings.Replace(base, "60", "NaN", 1),
		strings.Replace(base, "60", "101", 1),
		strings.Replace(base, "Test authors", "", 1),
		strings.Replace(base, "release-1", "", 1),
		strings.Replace(base, "2026-11-01", "bad-date", 1),
		strings.Replace(base, "public\thttps://livebench.ai/results", "external\thttps://epoch.ai/benchmarks/results", 1),
	} {
		if _, err := PreviewSetupLeaderboard(writeLeaderboardFile(t, []string{bad})); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := PreviewSetupLeaderboard(writeLeaderboardFile(t, []string{base, base})); err == nil {
		t.Fatal("duplicate accepted")
	}
	ref := row("acme", "known", "coding", "bench", "main", "pass_rate", "40", "cli", "public", "https://livebench.ai/results", "2026-11-01")
	for _, mismatch := range []string{strings.Replace(ref, "release-1", "release-2", 1), strings.Replace(ref, "standard", "high", 1), strings.Replace(ref, "\tcli\t", "\tother\t", 1)} {
		rec, err := PreviewSetupLeaderboard(writeLeaderboardFile(t, []string{base, mismatch}))
		if err != nil {
			t.Fatal(err)
		}
		seat, _ := seatFor(rec, "leaderboard-estimate")
		if seat.Level != nil {
			t.Fatalf("incomparable reference accepted: %+v", seat)
		}
	}
	op := strings.Replace(ref, "known", "operator", 1)
	rec, err := PreviewSetupLeaderboard(writeLeaderboardFile(t, []string{base, op}))
	if err != nil {
		t.Fatal(err)
	}
	seat, _ := seatFor(rec, "leaderboard-estimate")
	if seat.Level != nil {
		t.Fatal("operator reference accepted")
	}
}

func TestLeaderboardEvidenceTextAndJSON(t *testing.T) {
	fixture(t)
	setupModelsOnlyFixture(t, map[string]struct {
		Band   int
		Source string
	}{"known": {2, fleet.BandDeclared}})
	ref := row("acme", "known", "coding", "bench", "main", "pass_rate", "40", "cli", "public", "https://livebench.ai/results", "2026-11-01")
	target := row("acme", "target", "coding", "bench", "main", "pass_rate", "60", "cli", "public", "https://livebench.ai/results", "2026-11-01")
	rec, err := PreviewSetupLeaderboard(writeLeaderboardFile(t, []string{ref, target}))
	if err != nil {
		t.Fatal(err)
	}
	var text bytes.Buffer
	renderSetup(&text, rec)
	encoded, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"known score 40", "trusted reference L2", "2026-11-01", "Test authors", "https://creativecommons.org/licenses/by/4.0/"} {
		if !strings.Contains(text.String(), want) || !strings.Contains(string(encoded), want) {
			t.Errorf("missing %q in text or JSON", want)
		}
	}
}

func TestSetupSeatsUseOfflineEvidenceAndRevalidate(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "reference", band: 4, bandSource: fleet.BandDeclared, active: true, bench: true},
		{name: "unknown", active: true, bench: true},
	})
	ref := row("acme", "reference-model", "coding", "livebench-coding", "main", "pass_rate", "40", "cli", "public", "https://livebench.ai/results", "2026-11-01")
	target := row("acme", "unknown-model", "coding", "livebench-coding", "main", "pass_rate", "60", "cli", "public", "https://livebench.ai/results", "2026-11-01")
	path := writeLeaderboardFile(t, []string{ref, target})
	preview, err := PreviewSetup(path)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range preview.Seats {
		if s.Member == "unknown" && s.Source == SourceEstimated && s.Level != nil && *s.Level == 4 {
			found = true
		}
		if s.Member == "reference" && s.Source != SourceShipped {
			t.Fatalf("known level replaced: %+v", s)
		}
	}
	if !found || len(preview.Evidence) < 2 || !warningContains(preview, "single board") {
		t.Fatalf("missing estimate or provenance: %+v", preview)
	}
	actor := caller{name: "owner", person: true}
	if _, err := ApplySetup(actor, preview.PlanID); err == nil {
		t.Fatal("missing evidence accepted")
	}
	if err := os.WriteFile(path, []byte(leaderboardHeader+ref+"\n"+strings.Replace(target, "60", "20", 1)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplySetup(actor, preview.PlanID, path); err == nil {
		t.Fatal("changed evidence accepted")
	}
	if err := os.WriteFile(path, []byte(leaderboardHeader+ref+"\n"+target+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	applied, err := ApplySetup(actor, preview.PlanID, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UndoSetup(actor, applied.UndoID); err != nil {
		t.Fatal(err)
	}
}

func TestSetupLeaderboardCLISeatPreview(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "reference", band: 4, bandSource: fleet.BandDeclared, active: true, bench: true}, {name: "unknown", active: true, bench: true}})
	ref := row("acme", "reference-model", "coding", "livebench-coding", "main", "pass_rate", "40", "cli", "public", "https://livebench.ai/results", "2026-11-01")
	target := row("acme", "unknown-model", "coding", "livebench-coding", "main", "pass_rate", "60", "cli", "public", "https://livebench.ai/results", "2026-11-01")
	path := writeLeaderboardFile(t, []string{ref, target})
	output, err := invoke("setup", "--leaderboard", path, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var rec SetupRecord
	if err := json.Unmarshal([]byte(output), &rec); err != nil {
		t.Fatal(err)
	}
	text, err := invoke("setup", "--leaderboard", path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, rec.PlanID) || !strings.Contains(text, "estimated") || !strings.Contains(text, "Test authors") {
		t.Fatalf("text/JSON mismatch: %s", text)
	}
	if _, err := invoke("setup", "--leaderboard", path, "--apply", "--plan-id", "stale"); err == nil {
		t.Fatal("stale CLI plan accepted")
	}
}
