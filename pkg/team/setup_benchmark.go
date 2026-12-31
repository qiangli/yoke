package team

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"time"

	"github.com/qiangli/yoke/pkg/capability"
	"strings"
)

// PackCalibration is one agent-bench certificate pack's calibration status.
type PackCalibration struct {
	Pack       string
	Calibrated bool
	Note       string
}

// DefaultCalibration is the agent-bench certificate pack calibration table,
// read directly from agent-bench/README.md on 2026-12-30 (Sprint 1014):
// floor and steer are calibrated; l1, l2, review, manager, judge and
// skill-uptake are self-checked or need calibration but are not calibrated
// themselves; l5 is in progress. An unlisted or unconfirmed pack never
// certifies by default.
var DefaultCalibration = []PackCalibration{
	{Pack: "floor", Calibrated: true, Note: "calibrated (baseline floor)"},
	{Pack: "l1", Calibrated: false, Note: "self-checked (references pass, naive answers fail); calibration run pending"},
	{Pack: "l2", Calibrated: false, Note: "needs calibration (development data until golden l2/l1 separation is recorded)"},
	{Pack: "l3", Calibrated: false, Note: "no calibration status in the referenced table"},
	{Pack: "steer", Calibrated: true, Note: "calibrated (separates steerable agents on golden set)"},
	{Pack: "review", Calibrated: false, Note: "self-checked (reference passes; approve-all/reject-all/flag-everything fail); calibration run pending"},
	{Pack: "manager", Calibrated: false, Note: "self-checked (reference 10.0; naive l3-style 0.5); calibration run pending"},
	{Pack: "judge", Calibrated: false, Note: "self-checked (reference passes; keyword/fixed-tag/trivial strategies fail); calibration run pending"},
	{Pack: "l5", Calibrated: false, Note: "in progress (being added)"},
	{Pack: "skill-uptake", Calibrated: false, Note: "self-checked; live calibration pending"},
}

// CalibrationLookup resolves the pack calibration table shown in a benchmark
// preview. Tests override it; production falls back to DefaultCalibration.
var CalibrationLookup = func() ([]PackCalibration, string, error) {
	return DefaultCalibration, "agent-bench/README.md calibration table, read 2026-12-30 (Sprint 1014)", nil
}

// BenchmarkCostLookup uses only explicitly tagged comparable eval records.
// Older ledger rows lack pack/protocol and verified USD provenance and cannot
// safely be treated as estimates for a certificate run.
var BenchmarkCostLookup = benchmarkHistoryCost

func benchmarkHistoryCost(agent string, packs []string) (SetupCost, error) {
	c := SetupCost{TokensBasis: "not_known", MoneyBasis: "not_known", DurationBasis: "not_known"}
	records, err := capability.ReadLedger()
	if err != nil {
		return c, err
	}
	if len(packs) == 0 {
		return c, nil
	}
	var tokens, ms, micro int64
	tokOK, timeOK, moneyOK := true, true, true
	var samples []string
	for _, pack := range packs {
		var bestTokens, bestMS, bestMoney int64
		var nt, nd, nm int
		for _, r := range records {
			if r.Source != capability.SourceEval || r.Agent != agent || r.BenchPack != pack || r.BenchProtocol != "agent-bench-certify-v1" || r.BenchK != 1 {
				continue
			}
			if r.TokensIn >= 0 && r.TokensOut >= 0 && r.TokensIn+r.TokensOut > 0 {
				nt++
				if r.TokensIn+r.TokensOut > bestTokens {
					bestTokens = r.TokensIn + r.TokensOut
				}
			}
			if r.WallMS > 0 {
				nd++
				if r.WallMS > bestMS {
					bestMS = r.WallMS
				}
			}
			if r.CostUSDVerified && r.CostMicro > 0 {
				nm++
				if r.CostMicro > bestMoney {
					bestMoney = r.CostMicro
				}
			}
		}
		samples = append(samples, fmt.Sprintf("%s: tokens=%d wall=%d verified_usd=%d", pack, nt, nd, nm))
		tokOK = tokOK && nt > 0
		timeOK = timeOK && nd > 0
		moneyOK = moneyOK && nm > 0
		tokens += bestTokens
		ms += bestMS
		micro += bestMoney
	}
	basis := "local eval ledger; same tool:model, pack, agent-bench-certify-v1, k=1; sum of per-pack maxima; samples " + strings.Join(samples, "; ")
	if tokOK {
		c.Tokens = &tokens
		c.TokensBasis = basis + " (input + output tokens)"
	}
	if timeOK {
		c.Duration = (time.Duration(ms) * time.Millisecond).String()
		c.DurationBasis = basis + " (wall time)"
	}
	if moneyOK {
		usd := float64(micro) / 1e6
		c.Money = &usd
		c.MoneyBasis = basis + " (verified USD)"
	}
	return c, nil
}

// runBenchmarkCertify executes the confirmed run. It shells to the installed
// bashy binary's own `leaderboard certify` verb — the one path
// (pkg/capability/ladder_certify.go) allowed to write a certificate — rather
// than duplicating that logic here. Tests override this with a fake; it is
// never called in a unit test.
var runBenchmarkCertify = func(agent string, packs []string) error {
	cmd := exec.Command("bashy", "leaderboard", "certify", "--agent", agent, "--packs", strings.Join(packs, ","))
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}

func calibratedPacks(table []PackCalibration) []string {
	out := make([]string, 0, len(table))
	for _, p := range table {
		if p.Calibrated && p.Pack == "steer" {
			out = append(out, p.Pack)
		}
	}
	sort.Strings(out)
	return out
}

// PreviewSetupBenchmark previews what a confirmed `--benchmark AGENT --apply`
// would run: units, provenance and totals for cost, and which packs are
// calibrated (so an uncalibrated pack is visibly excluded, never silently
// certified). It never runs anything.
func PreviewSetupBenchmark(agent string) (SetupRecord, error) {
	rec, _, err := previewSetupBenchmark(agent)
	return rec, err
}

func previewSetupBenchmark(agent string) (SetupRecord, []string, error) {
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return SetupRecord{}, nil, refuse("bashy team setup --benchmark AGENT", "name an agent")
	}
	cat := setupFleetCatalog()
	if _, ok := cat.Agent(agent); !ok {
		return SetupRecord{}, nil, refuse("bashy agent list", "unknown agent %q", agent)
	}
	table, source, err := CalibrationLookup()
	if err != nil {
		return SetupRecord{}, nil, err
	}
	calibrated := calibratedPacks(table)
	a, tool, model, bindingErr := cat.Binding(agent)
	if bindingErr != nil {
		return SetupRecord{}, nil, bindingErr
	}
	a.Tool, a.Model = tool.Name, model.Name
	cost, err := BenchmarkCostLookup(a.MatrixKey(), calibrated)
	if err != nil {
		return SetupRecord{}, nil, err
	}
	rec := SetupRecord{
		Version: SetupSchema, Status: StatusPreview, Seats: []SetupSeat{}, Warnings: []string{}, NextSteps: []string{},
		Evidence: []EvidenceRef{{Kind: "local", Agent: agent, Detail: "calibration table: " + source}},
		Cost:     &cost,
	}
	rec.Seats = append(rec.Seats, SetupSeat{
		Role: "benchmark", Member: agent, Action: ActionAdvise,
		Reason: fmt.Sprintf("would run calibrated packs: %s", strings.Join(calibrated, ",")),
	})
	for _, p := range table {
		if p.Pack == "floor" {
			rec.Warnings = append(rec.Warnings, "pack floor is a calibrated baseline only; leaderboard certify does not support it")
		}
		if !p.Calibrated {
			rec.Warnings = append(rec.Warnings, fmt.Sprintf("pack %s is not calibrated (%s): running it gives no certificate", p.Pack, p.Note))
		}
	}
	if len(calibrated) == 0 {
		rec.Warnings = append(rec.Warnings, "no calibrated pack is available; a benchmark apply with a plan ID would certify nothing")
	}
	rec.NextSteps = append(rec.NextSteps, fmt.Sprintf(
		"confirm with `bashy team setup --benchmark %s --apply --plan-id <this plan>` — separate consent; runs only the calibrated packs listed above", agent))
	rec.PlanID = setupPlanID(struct {
		Record        SetupRecord
		Packs         []string
		Model, Target string
	}{rec, calibrated, model.Name, model.Target()})
	return rec, calibrated, nil
}

// ApplySetupBenchmark runs the confirmed benchmark: only calibrated packs,
// never certifying from missing or uncalibrated evidence, and only after
// the exact plan a person approved (recomputed and compared, same staleness
// discipline as ApplySetup).
func ApplySetupBenchmark(agent, planID string) (SetupRecord, error) {
	if _, err := setupPersonWriter(); err != nil {
		return SetupRecord{}, err
	}
	rec, calibrated, err := previewSetupBenchmark(agent)
	if err != nil {
		return SetupRecord{}, err
	}
	if rec.PlanID != planID {
		return SetupRecord{}, refuse("bashy team setup --benchmark "+agent, "plan %s is stale (current is %s); re-run the preview and approve it again", planID, rec.PlanID)
	}
	if len(calibrated) == 0 {
		return SetupRecord{}, refuse("bashy team setup --benchmark "+agent, "no calibrated pack is available; an uncalibrated pack gives no certificate")
	}
	if err := runBenchmarkCertify(agent, calibrated); err != nil {
		return rec, refuse("bashy team setup --benchmark "+agent+" --apply", "benchmark run: %v", err)
	}
	rec.Status = StatusApplied
	rec.Seats[0].Action = ActionApply
	return rec, nil
}
