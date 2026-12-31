package team

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
)

// SetupSchema is the `team setup` record envelope version.
const SetupSchema = "bashy-team-setup-v1"

// Source values for a seat's level (distinct from BandSource, which is the
// fleet's own evidence vocabulary: derived, declared, operator, measured, cascade).
const (
	SourceMeasuredHere = "measured_here"
	SourceShipped      = "shipped"
	SourceOperator     = "operator"
	SourceEstimated    = "estimated"
	SourceUnknown      = "unknown"
)

// Seat actions.
const (
	ActionApply     = "apply"
	ActionAdvise    = "advise"
	ActionUnchanged = "unchanged"
	ActionVacant    = "vacant"
)

// Record statuses.
const (
	StatusPreview   = "preview"
	StatusApplied   = "applied"
	StatusPartial   = "partial"
	StatusUnchanged = "unchanged"
	StatusUndone    = "undone"
)

// setupRoleOrder fixes the custom reporting chain this story proposes,
// steward down: supervisor -> manager -> builder.
var setupRoleOrder = []string{"supervisor", "manager", "builder"}

var setupRequiredBand = map[string][2]int{
	"supervisor": {5, 5},
	"manager":    {4, 4},
	"builder":    {1, 3},
}

var setupParent = map[string]string{
	"supervisor": "steward",
	"manager":    "supervisor",
	"builder":    "manager",
}

// SetupSeat is one proposed or applied seat in a `team setup` record.
type SetupSeat struct {
	Role       string `json:"role"`
	Member     string `json:"member,omitempty"`
	Model      string `json:"model,omitempty"`
	Target     string `json:"target,omitempty"`
	Level      *int   `json:"level,omitempty"`
	Source     string `json:"source,omitempty"`
	BandSource string `json:"band_source,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Action     string `json:"action"`
}

// SetupCost is a benchmark preview's resource estimate. Each field is either
// a known number with its basis, or nil/empty when not known.
type SetupCost struct {
	Tokens        *int64   `json:"tokens,omitempty"`
	TokensBasis   string   `json:"tokens_basis,omitempty"`
	Money         *float64 `json:"money,omitempty"`
	MoneyBasis    string   `json:"money_basis,omitempty"`
	QuotaPercent  *float64 `json:"quota_percent,omitempty"`
	Duration      string   `json:"duration,omitempty"`
	DurationBasis string   `json:"duration_basis,omitempty"`
}

// EvidenceRef documents where a level came from: this host's own binding
// evidence, or an attributed offline leaderboard entry.
type EvidenceRef struct {
	Kind    string `json:"kind"` // local | board
	Agent   string `json:"agent,omitempty"`
	Board   string `json:"board,omitempty"`
	Link    string `json:"link,omitempty"`
	Date    string `json:"date,omitempty"`
	Licence string `json:"licence,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// SetupRecord is the `team setup` preview/apply/undo envelope. Text and JSON
// output share this one record.
type SetupRecord struct {
	Version   string               `json:"version"`
	PlanID    string               `json:"plan_id"`
	Status    string               `json:"status"`
	Seats     []SetupSeat          `json:"seats"`
	Warnings  []string             `json:"warnings"`
	NextSteps []string             `json:"next_steps"`
	Evidence  []EvidenceRef        `json:"evidence"`
	Brackets  []LeaderboardBracket `json:"brackets,omitempty"`
	Cost      *SetupCost           `json:"cost,omitempty"`
	UndoID    string               `json:"undo_id,omitempty"`
}

// setupCandidate is one active fleet member considered for a seat.
type setupCandidate struct {
	name       string
	model      string
	target     string
	band       int
	source     string // measured_here | shipped | unknown
	bandSource string // fleet's own vocabulary
}

func evidenceRank(source string) int {
	switch source {
	case SourceMeasuredHere:
		return 3
	case SourceOperator, SourceShipped:
		return 2
	case SourceEstimated:
		return 1
	default:
		return 0
	}
}

// bandSourceToSetupSource maps the fleet's evidence vocabulary onto this
// story's seat-level vocabulary. Only derived gates establish local measurement;
// a model seed labeled measured does not itself prove a current binding measurement.
func bandSourceToSetupSource(bandSource string) string {
	switch bandSource {
	case fleet.BandDerived:
		return SourceMeasuredHere
	case fleet.BandOperator, fleet.SeatProvisional:
		return SourceOperator
	case fleet.BandDeclared, fleet.BandCascade:
		return SourceShipped
	default:
		return SourceUnknown
	}
}

// setupCandidates lists this host's active fleet members with their
// effective level and its evidence, validating local evidence first (the
// fleet ladder's own derived/seeded standings) ahead of anything shipped or
// estimated. Run counts alone confer no level: an agent with no standing and
// no seat is unknown, never defaulted to band 1.
func setupCandidates(cat *fleet.Catalog) ([]setupCandidate, error) {
	agents, errs := cat.Agents()
	if len(agents) == 0 && len(errs) > 0 {
		return nil, errs[0]
	}
	ladderData, err := cat.Ladder()
	if err != nil {
		return nil, err
	}
	standings, _ := cat.Standings(ladderData)
	out := make([]setupCandidate, 0, len(agents))
	for _, a := range agents {
		if a.Retired != nil || a.Ephemeral || a.ClonedFrom != "" || !cat.AgentActive(a) {
			continue
		}
		c := setupCandidate{name: a.Name, source: SourceUnknown}
		if _, _, m, err := cat.Binding(a.Name); err == nil {
			c.model, c.target = m.Name, m.Target()
		}
		if st, ok := standings[a.Name]; ok && st.Band > 0 {
			c.band, c.bandSource = st.Band, st.Source
			c.source = bandSourceToSetupSource(st.Source)
			if c.source == SourceUnknown {
				// An unverified seed is not a measurement. Keep any lower
				// band actually established by the binding-checked gates.
				c.band = st.Derived
				if c.band > 0 {
					c.source, c.bandSource = SourceMeasuredHere, fleet.BandDerived
				}
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

// bestFor picks the strongest candidate in pool suitable for [lo,hi], else
// the strongest available fallback, breaking ties by evidence rank then by
// canonical id. ok is false when pool is empty.
func bestFor(pool []setupCandidate, lo, hi int) (setupCandidate, bool) {

	if len(pool) == 0 {
		return setupCandidate{}, false
	}
	rank := func(c setupCandidate) (int, int, int) {
		suited := 0
		if c.band >= lo && c.band <= hi {
			suited = 1
		}
		return suited, c.band*10 + evidenceRank(c.source), -1
	}
	best := pool[0]
	bs, be, _ := rank(best)
	for _, c := range pool[1:] {
		cs, ce, _ := rank(c)
		if cs > bs || (cs == bs && ce > be) || (cs == bs && ce == be && c.name < best.name) {
			best, bs, be = c, cs, ce
		}
	}
	return best, true
}

func removeCandidate(pool []setupCandidate, name string) []setupCandidate {
	out := make([]setupCandidate, 0, len(pool))
	for _, c := range pool {
		if c.name != name {
			out = append(out, c)
		}
	}
	return out
}

func intPtr(n int) *int { return &n }

func seatFromCandidate(role string, c setupCandidate, action string) SetupSeat {
	seat := SetupSeat{Role: role, Member: c.name, Model: c.model, Target: c.target, Source: c.source, BandSource: c.bandSource, Action: action}
	if c.band > 0 {
		seat.Level = intPtr(c.band)
	}
	return seat
}

// buildSetupProposal computes the seat proposal from the current team graph
// and fleet evidence. It never writes anything and is the single source of
// truth both PreviewSetup and ApplySetup compute from, so a plan_id computed
// by one matches the other when nothing has changed in between.
func buildSetupProposal(g graph, cat *fleet.Catalog, boardPaths ...string) (SetupRecord, error) {
	rec := SetupRecord{Version: SetupSchema, Status: StatusPreview, Seats: []SetupSeat{}, Warnings: []string{}, NextSteps: []string{}, Evidence: []EvidenceRef{}}
	pool, err := setupCandidates(cat)
	if err != nil {
		return rec, err
	}
	if len(boardPaths) > 0 && boardPaths[0] != "" {
		board, err := previewSetupLeaderboard(boardPaths[0], true)
		if err != nil {
			return rec, err
		}
		rec.Evidence = append(rec.Evidence, board.Evidence...)
		rec.Brackets = append(rec.Brackets, board.Brackets...)
		rec.Warnings = append(rec.Warnings, board.Warnings...)
		rec.NextSteps = append(rec.NextSteps, board.NextSteps...)
		rec.NextSteps = append(rec.NextSteps, "To apply this preview, a person can run `bashy team setup --leaderboard FILE --apply --plan-id ID` with the same file and this plan ID.")
		for i := range pool {
			if pool[i].band > 0 {
				continue
			}
			for _, estimate := range board.Seats {
				if estimate.Member == pool[i].model && estimate.Level != nil {
					pool[i].band, pool[i].source = *estimate.Level, SourceEstimated
				}
			}
		}
	}
	if len(pool) == 0 {
		rec.Warnings = append(rec.Warnings, "no active team member on this host: run `bashy agent verify` to find or repair a usable tool:model binding, then re-run `bashy team setup`")
		for _, role := range setupRoleOrder {
			rec.Seats = append(rec.Seats, SetupSeat{Role: role, Action: ActionVacant, Reason: "no active fleet member"})
		}
		rec.Seats = append(rec.Seats,
			SetupSeat{Role: "steward", Action: ActionAdvise, Reason: "no active fleet member"},
			SetupSeat{Role: "assistant", Action: ActionVacant, Reason: "no active fleet member"})
		rec.PlanID = setupPlanID(rec)
		return rec, nil
	}

	chosen := map[string]setupCandidate{}
	working := pool
	for _, role := range setupRoleOrder {
		band := setupRequiredBand[role]
		pick, ok := bestFor(working, band[0], band[1])
		if !ok {
			// Reuse the best member for this seat when distinct members run out.
			pick, _ = bestFor(pool, band[0], band[1])
		} else {
			working = removeCandidate(working, pick.name)
		}
		chosen[role] = pick
		action := ActionApply
		reason := fmt.Sprintf("%s: active, band %s", pick.name, bandText(pick))
		if pick.band < band[0] || pick.band > band[1] {
			if pick.band == 0 {
				reason = fmt.Sprintf("%s: active, level unknown — no known suitable member for this seat", pick.name)
			} else {
				reason = fmt.Sprintf("%s: active, band %s — no known L%d-%d member; strongest available fallback", pick.name, bandText(pick), band[0], band[1])
			}
			risk := "weak oversight"
			if role == "manager" {
				risk = "planning errors"
			} else if role == "builder" {
				risk = "narrower independent review"
			}
			rec.Warnings = append(rec.Warnings, fmt.Sprintf(
				"%s seat: %s. Confirm with real evidence: `bashy team setup --benchmark %s` (run local gated packs) or `bashy team setup --leaderboard FILE` (offline public estimate).",
				role, risk, pick.name))
		}
		seat := seatFromCandidate(role, pick, action)
		seat.Reason = reason
		rec.Seats = append(rec.Seats, seat)
		rec.Evidence = append(rec.Evidence, EvidenceRef{Kind: "fleet", Agent: pick.name, Detail: fmt.Sprintf("fleet standing: band %s, source %s, band source %s", bandText(pick), orUnknown(pick.source), orUnknown(pick.bandSource))})
	}
	if chosen["supervisor"].name != "" && chosen["supervisor"].name == chosen["manager"].name {
		rec.Warnings = append(rec.Warnings, fmt.Sprintf("lost independent review: %s holds both supervisor and manager (fleet too small for distinct seats)", chosen["supervisor"].name))
	}

	// Steward: advice only. A person must claim the seat; this surface never
	// writes the steward registry.
	stewardPick, _ := bestFor(pool, 5, 5)
	if stewardPick.name == "" {
		stewardPick, _ = bestFor(pool, 0, MaxSetupBand)
	}
	stewardSeat := seatFromCandidate("steward", stewardPick, ActionAdvise)
	stewardSeat.Reason = fmt.Sprintf("advice only: %s is the strongest available candidate; a person must authorize the seat", stewardPick.name)
	rec.Seats = append(rec.Seats, stewardSeat)
	if stewardPick.band != 5 {
		rec.Warnings = append(rec.Warnings, fmt.Sprintf("steward seat: weak oversight without a known L5. Check `bashy team setup --benchmark %s` or `bashy team setup --leaderboard FILE` for an offline public estimate.", stewardPick.name))
	}
	rec.NextSteps = append(rec.NextSteps, fmt.Sprintf(
		"To start %s as steward, a person can run `bashy steward start --agent %s` and follow the attended authorization prompts.", stewardPick.name, stewardPick.name))

	// Assistant: applied through the existing team-assign-assistant path.
	candidates, err := AssistantCandidates()
	if err != nil {
		return rec, err
	}
	var assistantPick *AssistantCandidate
	for i := range candidates {
		if c, ok := lookupCandidate(pool, candidates[i].Name); ok {
			if assistantPick == nil || betterAssistant(c, lookupOrZero(pool, assistantPick.Name)) {
				cp := candidates[i]
				assistantPick = &cp
			}
		}
	}
	assistantSeat := SetupSeat{Role: "assistant", Action: ActionVacant, Reason: "no bench member available"}
	if assistantPick != nil {
		c, _ := lookupCandidate(pool, assistantPick.Name)
		assistantSeat = seatFromCandidate("assistant", c, ActionApply)
		assistantSeat.Member = assistantPick.Name
		assistantSeat.Reason = fmt.Sprintf("%s: enabled team member, band %s", assistantPick.Name, bandText(c))
	}
	rec.Seats = append(rec.Seats, assistantSeat)
	if assistantPick != nil && (assistantSeat.Level == nil || *assistantSeat.Level != 5) {
		rec.Warnings = append(rec.Warnings, fmt.Sprintf("assistant seat: weak oversight without a known L5. Check `bashy team setup --benchmark %s` or `bashy team setup --leaderboard FILE` for an offline public estimate.", assistantPick.Name))
	}

	rec.PlanID = setupPlanID(rec)
	return rec, nil
}

// MaxSetupBand bounds the fallback search for an advisory steward candidate.
const MaxSetupBand = fleet.MaxBand

// setupFleetCatalog resolves the fleet catalog a setup proposal consults.
// Tests override it with an isolated catalog (fleet.WithRoot +
// fleet.WithoutCloudOverlay + fleet.WithBaselineFS(fstest.MapFS{})) so a
// unit test never reads this host's real fleet; production uses the
// ordinary fleet.New().
var setupFleetCatalog = fleet.New

func lookupCandidate(pool []setupCandidate, name string) (setupCandidate, bool) {
	for _, c := range pool {
		if c.name == name {
			return c, true
		}
	}
	return setupCandidate{}, false
}

func lookupOrZero(pool []setupCandidate, name string) setupCandidate {
	c, _ := lookupCandidate(pool, name)
	return c
}

func betterAssistant(a, b setupCandidate) bool {
	if a.band != b.band {
		return a.band > b.band
	}
	if evidenceRank(a.source) != evidenceRank(b.source) {
		return evidenceRank(a.source) > evidenceRank(b.source)
	}
	return a.name < b.name
}

func bandText(c setupCandidate) string {
	if c.band <= 0 {
		return "unknown"
	}
	return "L" + strconv.Itoa(c.band)
}

func orUnknown(s string) string {
	if s == "" {
		return SourceUnknown
	}
	return s
}

// setupPlanID binds the complete preview and any state on which it depends.
func setupPlanID(value any) string {
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return "plan-" + fmt.Sprintf("%x", sum[:16])
}

func setupChangeWarnings(rec *SetupRecord, r roster) {
	for _, seat := range rec.Seats {
		if seat.Action != ActionApply {
			continue
		}
		if seat.Role == "assistant" {
			if r.Assistant != "" && r.Assistant != seat.Member {
				rec.Warnings = append(rec.Warnings, fmt.Sprintf("setup change: assistant holder %q will change to %q", r.Assistant, seat.Member))
			}
			continue
		}
		role, ok := r.Roles[seat.Role]
		if !ok || !isSetupManagedLabel(seat.Role) {
			continue
		}
		if role.Holder != "" && role.Holder != seat.Member {
			rec.Warnings = append(rec.Warnings, fmt.Sprintf("setup change: %s holder %q will change to %q", seat.Role, role.Holder, seat.Member))
		}
		if role.Scope != "host" {
			rec.Warnings = append(rec.Warnings, fmt.Sprintf("setup change: %s scope %q will change to host", seat.Role, role.Scope))
		}
		if role.ReportsTo != setupParent[seat.Role] {
			rec.Warnings = append(rec.Warnings, fmt.Sprintf("setup change: %s parent %q will change to %q", seat.Role, role.ReportsTo, setupParent[seat.Role]))
		}
	}
}

func bindSetupPlan(rec *SetupRecord, r roster) {
	setupChangeWarnings(rec, r)
	roles := map[string]Role{}
	for _, label := range setupRoleOrder {
		if role, ok := r.Roles[label]; ok {
			roles[label] = role
		}
	}
	rec.PlanID = ""
	rec.PlanID = setupPlanID(struct {
		Record    SetupRecord
		Roles     map[string]Role
		Assistant string
		Holds     []assistantHold
	}{*rec, roles, r.Assistant, r.Holds})
}

// PreviewSetup computes the read-only team setup proposal. It never writes.
func PreviewSetup(boardPaths ...string) (SetupRecord, error) {
	path, err := storePath()
	if err != nil {
		return SetupRecord{}, err
	}
	now := time.Now()
	r, err := load(path)
	if err != nil {
		return SetupRecord{}, err
	}
	r.refresh(now)
	g, err := setupGraph(r, now)
	if err != nil {
		return SetupRecord{}, err
	}
	rec, err := buildSetupProposal(g, setupFleetCatalog(), boardPaths...)
	if err == nil {
		bindSetupPlan(&rec, r)
	}
	return rec, err
}
