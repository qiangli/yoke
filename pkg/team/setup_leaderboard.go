package team

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"math"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/ladder/seedfit"
)

// leaderboardBoard is one public source this story is cleared to import
// offline (Sprint 1014, RILKE-ON-1 point 2, b2d1a883105c-prior-art.md):
// LiveBench's published results under CC BY 4.0, and Epoch AI's own
// internal results under Epoch AI's Creative Commons Attribution terms.
// Aider Polyglot and the Hugging Face Open LLM Leaderboard are excluded —
// their data rights were not established here — and are not in this table.
type leaderboardBoard struct{ Name, Licence string }

func boardFor(sourceURL string) (leaderboardBoard, error) {
	u, err := url.Parse(sourceURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" {
		return leaderboardBoard{}, fmt.Errorf("source_url is not a cleared board link")
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "livebench.ai" && u.Path != "" && u.Path != "/":
		return leaderboardBoard{"LiveBench", "CC BY 4.0"}, nil
	case host == "github.com" && (u.Path == "/LiveBench/LiveBench" || strings.HasPrefix(u.Path, "/LiveBench/LiveBench/")):
		return leaderboardBoard{"LiveBench", "CC BY 4.0"}, nil
	case host == "epoch.ai" && strings.HasPrefix(u.Path, "/benchmarks/"):
		return leaderboardBoard{"Epoch AI", "CC BY (Epoch AI internal-results licence)"}, nil
	}
	return leaderboardBoard{}, fmt.Errorf("source_url is not a cleared board link")
}

func parseLeaderboardScore(metric, score string) (float64, bool) {
	v, reason := seedfit.ParseScore(metric, score)
	return v, reason == "" && !math.IsNaN(v) && !math.IsInf(v, 0)
}

type scoreGroup struct{ area, benchmark, release, variant, metric, harness, effort string }

type reference struct {
	level int
	score float64
}

// PreviewSetupLeaderboard computes an offline, attributed level estimate for
// every model in path that the fleet does not already have a known level
// for, bracketed against this fleet's own already-known model levels on the
// same board and comparable metric (reused matrix format: pkg/ladder/seedfit
// ReadMatrix). It never writes, and an estimate never overrides a measured
// or shipped level. Setup proposals use estimates only for candidates whose
// effective level is unknown.
func PreviewSetupLeaderboard(path string) (SetupRecord, error) {
	return previewSetupLeaderboard(path, false)
}

func previewSetupLeaderboard(path string, includeKnown bool) (SetupRecord, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "name an offline leaderboard file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "open %s: %v", path, err)
	}
	rows, err := seedfit.ReadMatrix(bytes.NewReader(data))
	if err != nil {
		return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s: %v", path, err)
	}

	cat := setupFleetCatalog()
	models, _ := cat.Models()
	known := map[string]int{}
	for _, m := range models {
		if m.Band > 0 && (m.BandSource == fleet.BandDeclared || m.BandSource == fleet.BandMeasured || m.BandSource == fleet.BandDerived) {
			known[m.Name] = m.Band
		}
	}

	rec := SetupRecord{Version: SetupSchema, Status: StatusPreview, Seats: []SetupSeat{}, Warnings: []string{}, NextSteps: []string{}, Evidence: []EvidenceRef{}}
	sum := sha256.Sum256(data)
	rec.Evidence = append(rec.Evidence, EvidenceRef{Kind: "file", Detail: fmt.Sprintf("offline file SHA-256 %x", sum)})
	boards := map[string][]seedfit.Row{}
	seen := map[string]bool{}
	for _, r := range rows {
		if strings.TrimSpace(r.SourceURL) == "" || strings.TrimSpace(r.Date) == "" {
			return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s:%d: missing source_url or date (attribution required)", path, r.Line)
		}
		b, err := boardFor(r.SourceURL)
		if err != nil {
			return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s:%d: %v", path, r.Line, err)
		}
		if r.Model == "" || r.Area == "" || r.Benchmark == "" || r.Release == "" || r.Variant == "" || r.Metric == "" || r.Harness == "" || r.Effort == "" || r.Authors == "" || r.LicenceURL == "" {
			return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s:%d: missing comparison or attribution fields", path, r.Line)
		}
		if _, err := time.Parse("2006-01-02", r.Date); err != nil {
			return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s:%d: invalid date", path, r.Line)
		}
		if b.Name == "Epoch AI" && r.SourceType != "epoch-internal" {
			return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s:%d: Epoch AI rows require explicit epoch-internal provenance", path, r.Line)
		}
		if b.Name == "LiveBench" && r.SourceType != "public" {
			return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s:%d: LiveBench rows require public provenance", path, r.Line)
		}
		if (b.Name == "LiveBench" && r.LicenceURL != "https://creativecommons.org/licenses/by/4.0/") || (b.Name == "Epoch AI" && r.LicenceURL != "https://epoch.ai/benchmarks") {
			return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s:%d: invalid licence link", path, r.Line)
		}
		if _, ok := parseLeaderboardScore(r.Metric, r.Score); !ok {
			return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s:%d: invalid scaled score", path, r.Line)
		}
		key := strings.Join([]string{b.Name, r.Model, r.Area, r.Benchmark, r.Release, r.Variant, r.Metric, r.Harness, r.Effort}, "\x00")
		if seen[key] {
			return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s:%d: duplicate comparable model row", path, r.Line)
		}
		seen[key] = true
		boards[b.Name] = append(boards[b.Name], r)
		referenceLabel := "target or ineligible reference"
		if level, ok := known[r.Model]; ok {
			referenceLabel = fmt.Sprintf("trusted reference L%d", level)
		}
		rec.Evidence = append(rec.Evidence, EvidenceRef{
			Kind: "board", Board: b.Name, Link: r.SourceURL, Date: r.Date, Licence: b.Licence,
			Detail: fmt.Sprintf("%s score %s; %s %s release %s, %s, %s, harness %s, effort %s; authors %s; licence %s; normalized for comparison", r.Model, r.Score, r.Area, r.Benchmark, r.Release, r.Variant, r.Metric, r.Harness, r.Effort, r.Authors, r.LicenceURL) + "; " + referenceLabel,
		})
	}
	if len(boards) == 0 {
		return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s: no usable rows", path)
	}

	targets := map[string]bool{}
	for _, r := range rows {
		if _, isKnown := known[r.Model]; (includeKnown || !isKnown) && r.Model != "" {
			targets[r.Model] = true
		}
	}
	if len(targets) == 0 {
		rec.Warnings = append(rec.Warnings, "every model in this file already has a known local level; an estimate never replaces a measurement")
	}
	names := make([]string, 0, len(targets))
	for name := range targets {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, target := range names {
		level, warn := estimateAcrossBoards(boards, target, known)
		seat := SetupSeat{Role: "leaderboard-estimate", Member: target, Action: ActionAdvise}
		if level != nil {
			lvl := *level
			seat.Level, seat.Source = &lvl, SourceEstimated
			seat.Reason = fmt.Sprintf("~L%d, offline estimate bracketed against this fleet's known models", lvl)
		} else {
			seat.Source = SourceUnknown
			seat.Reason = "no usable same-board reference; level stays unknown"
		}
		rec.Seats = append(rec.Seats, seat)
		if warn != "" {
			rec.Warnings = append(rec.Warnings, fmt.Sprintf("%s: %s", target, warn))
		}
	}
	rec.NextSteps = append(rec.NextSteps, "an estimate is never a certificate; run `bashy team setup --benchmark AGENT --apply` for measured evidence on this host")
	rec.PlanID = setupPlanID(rec.Seats)
	return rec, nil
}

// estimateAcrossBoards brackets target's score against known reference
// models on each board separately (same benchmark/variant/metric only, so
// scores are comparable), then takes the lower level on disagreement
// between boards — the conservative-floor rule confirmed for this story
// (RILKE-ON-1 point 2: "Lower level on doubt: right").
func estimateAcrossBoards(boards map[string][]seedfit.Row, target string, known map[string]int) (*int, string) {
	names := make([]string, 0, len(boards))
	for name := range boards {
		names = append(names, name)
	}
	sort.Strings(names)
	var levels []int
	var warnings []string
	for _, name := range names {
		level, warn := estimateOnBoard(boards[name], target, known)
		if warn != "" {
			warnings = append(warnings, name+": "+warn)
		}
		if level != nil {
			levels = append(levels, *level)
		}
	}
	if len(levels) == 0 {
		return nil, strings.Join(warnings, "; ")
	}
	sort.Ints(levels)
	lvl := levels[0]
	switch {
	case len(names) == 1:
		warnings = append([]string{"single board"}, warnings...)
	case levels[0] != levels[len(levels)-1]:
		warnings = append([]string{"boards disagree, took the lower"}, warnings...)
	}
	return &lvl, strings.Join(warnings, "; ")
}

// estimateOnBoard brackets target's score within each comparable
// (benchmark, variant, metric) group on one board, taking the lowest level
// across groups so a model that looks strong on one sub-metric and weak on
// another is not credited with its best result.
func estimateOnBoard(rows []seedfit.Row, target string, known map[string]int) (*int, string) {
	groups := map[scoreGroup][]seedfit.Row{}
	for _, r := range rows {
		g := scoreGroup{r.Area, r.Benchmark, r.Release, r.Variant, r.Metric, r.Harness, r.Effort}
		groups[g] = append(groups[g], r)
	}
	var groupLevels []int
	incomplete := false
	belowAll := false
	for _, rowsInGroup := range groups {
		var targetScore *float64
		var refs []reference
		for _, r := range rowsInGroup {
			v, ok := parseLeaderboardScore(r.Metric, r.Score)
			if !ok {
				continue
			}
			if r.Model == target {
				score := v
				targetScore = &score
			} else if lvl, isKnown := known[r.Model]; isKnown {
				refs = append(refs, reference{level: lvl, score: v})
			}
		}
		if targetScore == nil || len(refs) == 0 {
			continue
		}
		var below, above *reference
		for i := range refs {
			r := refs[i]
			if r.score <= *targetScore {
				if below == nil || r.level < below.level {
					below = &refs[i]
				}
			} else if above == nil || r.score < above.score {
				above = &refs[i]
			}
		}
		switch {
		case below != nil && above != nil:
			groupLevels = append(groupLevels, below.level)
		case below != nil:
			groupLevels = append(groupLevels, below.level)
			incomplete = true // above every known reference in this group
		case above != nil:
			groupLevels = append(groupLevels, 1) // below every known reference: L1
			belowAll = true
		}
	}
	if len(groupLevels) == 0 {
		return nil, "no comparable same-board reference"
	}
	sort.Ints(groupLevels)
	lvl := groupLevels[0]
	warn := ""
	if belowAll {
		warn = "below all known references; L1 is a floor warning"
	}
	if incomplete {
		warn += "incomplete bracket (above all known references in at least one comparable run)"
	}
	return &lvl, warn
}
