package team

import (
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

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

var leaderboardHosts = map[string]leaderboardBoard{
	"livebench.ai": {Name: "LiveBench", Licence: "CC BY 4.0"},
	"github.com":   {Name: "LiveBench", Licence: "CC BY 4.0"}, // github.com/LiveBench/LiveBench release pages
	"epoch.ai":     {Name: "Epoch AI", Licence: "CC BY (Epoch AI internal-results licence)"},
}

func boardFor(sourceURL string) (leaderboardBoard, error) {
	u, err := url.Parse(strings.TrimSpace(sourceURL))
	if err != nil || u.Hostname() == "" {
		return leaderboardBoard{}, fmt.Errorf("source_url %q is not a usable link", sourceURL)
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	b, ok := leaderboardHosts[host]
	if !ok {
		return leaderboardBoard{}, fmt.Errorf("source_url host %q is not a cleared board (only LiveBench and Epoch AI results are cleared for offline import)", host)
	}
	return b, nil
}

func parseLeaderboardScore(s string) (float64, bool) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%"))
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}

type scoreGroup struct{ benchmark, variant, metric string }

type reference struct {
	level int
	score float64
}

// PreviewSetupLeaderboard computes an offline, attributed level estimate for
// every model in path that the fleet does not already have a known level
// for, bracketed against this fleet's own already-known model levels on the
// same board and comparable metric (reused matrix format: pkg/ladder/seedfit
// ReadMatrix). It never writes, and an estimate never overrides a measured
// or shipped level — see bandSourceToSetupSource, which this never calls
// into: PreviewSetup is the only place a seat's level is decided.
func PreviewSetupLeaderboard(path string) (SetupRecord, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "name an offline leaderboard file")
	}
	f, err := os.Open(path)
	if err != nil {
		return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "open %s: %v", path, err)
	}
	defer f.Close()
	rows, err := seedfit.ReadMatrix(f)
	if err != nil {
		return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s: %v", path, err)
	}

	cat := setupFleetCatalog()
	models, _ := cat.Models()
	known := map[string]int{}
	for _, m := range models {
		if m.Band > 0 && m.BandSource != fleet.BandCascade {
			known[m.Name] = m.Band
		}
	}

	rec := SetupRecord{Version: SetupSchema, Status: StatusPreview, Seats: []SetupSeat{}, Warnings: []string{}, NextSteps: []string{}, Evidence: []EvidenceRef{}}
	boards := map[string][]seedfit.Row{}
	for _, r := range rows {
		if strings.TrimSpace(r.SourceURL) == "" || strings.TrimSpace(r.Date) == "" {
			return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s:%d: missing source_url or date (attribution required)", path, r.Line)
		}
		b, err := boardFor(r.SourceURL)
		if err != nil {
			return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s:%d: %v", path, r.Line, err)
		}
		boards[b.Name] = append(boards[b.Name], r)
		rec.Evidence = append(rec.Evidence, EvidenceRef{
			Kind: "board", Board: b.Name, Link: r.SourceURL, Date: r.Date, Licence: b.Licence,
			Detail: fmt.Sprintf("%s: %s %s (%s)", r.Model, r.Benchmark, r.Variant, r.Metric),
		})
	}
	if len(boards) == 0 {
		return SetupRecord{}, refuse("bashy team setup --leaderboard FILE", "%s: no usable rows", path)
	}

	targets := map[string]bool{}
	for _, r := range rows {
		if _, isKnown := known[r.Model]; !isKnown && r.Model != "" {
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
		g := scoreGroup{benchmark: r.Benchmark, variant: r.Variant, metric: r.Metric}
		groups[g] = append(groups[g], r)
	}
	var groupLevels []int
	incomplete := false
	for _, rowsInGroup := range groups {
		var targetScore *float64
		var refs []reference
		for _, r := range rowsInGroup {
			v, ok := parseLeaderboardScore(r.Score)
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
				if below == nil || r.score > below.score {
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
		}
	}
	if len(groupLevels) == 0 {
		return nil, "no comparable same-board reference"
	}
	sort.Ints(groupLevels)
	lvl := groupLevels[0]
	warn := ""
	if incomplete {
		warn = "incomplete bracket (above all known references in at least one comparable run)"
	}
	return &lvl, warn
}
