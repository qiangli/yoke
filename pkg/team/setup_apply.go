package team

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/spf13/pflag"
)

// SetupUndoRecord is what ApplySetup persists so UndoSetup can reverse an
// apply. It lives inside team/roles.json (the setup_undo field), written by
// the same atomic save as the roles it records — never a second file.
type SetupUndoRecord struct {
	ID                  string          `json:"id"`
	At                  time.Time       `json:"at"`
	Actor               string          `json:"actor"`
	PlanID              string          `json:"plan_id"`
	Touched             []string        `json:"touched,omitempty"`
	Existed             map[string]bool `json:"existed,omitempty"`
	Before              map[string]Role `json:"before,omitempty"`
	After               map[string]Role `json:"after,omitempty"`
	OutsideDependencies map[string]Role `json:"outside_dependencies,omitempty"`
	AssistantTouched    bool            `json:"assistant_touched,omitempty"`
	AssistantBefore     string          `json:"assistant_before,omitempty"`
	AssistantAfter      string          `json:"assistant_after,omitempty"`
	Result              *SetupRecord    `json:"result,omitempty"`
	AfterAssistant      string          `json:"after_assistant,omitempty"`
	Used                bool            `json:"used,omitempty"`
}

var setupUndoSeq int64

func newSetupUndoID(now time.Time) string {
	setupUndoSeq++
	return fmt.Sprintf("setup-%s-%d", strconv.FormatInt(now.UnixNano(), 36), setupUndoSeq)
}

// completedSetupMatches only accepts a saved, unused result whose exact
// affected state and recomputed proposal still match the original approval.
func completedSetupMatches(r roster, u SetupUndoRecord, rec SetupRecord) bool {
	if u.Used || u.Result == nil || len(r.Holds) != 0 || r.Assistant != u.AfterAssistant {
		return false
	}
	for _, label := range setupRoleOrder {
		live, ok := r.Roles[label]
		after, expected := u.After[label]
		if ok != expected || (ok && !reflect.DeepEqual(live, after)) {
			return false
		}
	}
	original := *u.Result
	original.PlanID, original.Status, original.UndoID = "", StatusPreview, ""
	warnings := original.Warnings[:0:0]
	for _, warning := range original.Warnings {
		if !strings.HasPrefix(warning, "setup change: ") {
			warnings = append(warnings, warning)
		}
	}
	original.Warnings = warnings
	rec.PlanID = ""
	return reflect.DeepEqual(original, rec)
}

// setupSave is replaceable by tests to exercise failed commits.
var setupSave = save

func setupGraph(r roster, now time.Time) (graph, error) {
	fixed, err := spine(now, r)
	if err != nil {
		return nil, err
	}
	return fixed.withCustom(r, now), nil
}

var setupMutation = func(r *roster, now time.Time, m mutation) error {
	g, err := setupGraph(*r, now)
	if err != nil {
		return err
	}
	change, err := m.apply(r, g)
	if err != nil {
		return err
	}
	g, err = setupGraph(*r, now)
	if err != nil {
		return err
	}
	return g.validate(*r, change)
}

func setupFlags(parent, holder string) *pflag.FlagSet {
	f := pflag.NewFlagSet("setup", pflag.ContinueOnError)
	f.String("reports-to", "", "")
	f.String("scope", "", "")
	f.String("to", "", "")
	if parent != "" {
		_ = f.Set("reports-to", parent)
		_ = f.Set("scope", "host")
	}
	if holder != "" {
		_ = f.Set("to", holder)
	}
	return f
}

func ApplySetup(actor caller, planID string, boardPaths ...string) (SetupRecord, error) {
	if err := requireSetupPerson(actor); err != nil {
		return SetupRecord{}, err
	}
	planID = strings.TrimSpace(planID)
	if planID == "" {
		return SetupRecord{}, refuse("bashy team setup", "apply requires --plan-id from a current preview")
	}
	path, err := storePath()
	if err != nil {
		return SetupRecord{}, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return SetupRecord{}, err
	}
	lock, err := lockfile.Acquire(path+".lock", lockfile.Holder{Intent: "apply team setup"})
	if err != nil {
		return SetupRecord{}, err
	}
	defer lock.Release()
	r, err := load(path)
	if err != nil {
		return SetupRecord{}, err
	}
	now := time.Now()
	r.refresh(now)
	g, err := setupGraph(r, now)
	if err != nil {
		return SetupRecord{}, err
	}
	rec, err := buildSetupProposal(g, setupFleetCatalog(), boardPaths...)
	if err != nil {
		return SetupRecord{}, err
	}
	for i := len(r.SetupUndo) - 1; i >= 0; i-- {
		u := r.SetupUndo[i]
		if u.PlanID == planID && completedSetupMatches(r, u, rec) {
			result := *u.Result
			result.Status, result.UndoID = StatusUnchanged, ""
			return result, nil
		}
	}
	bindSetupPlan(&rec, r)
	if rec.PlanID != planID {
		return SetupRecord{}, refuse("bashy team setup", "plan %s is stale (current proposal is %s); re-run `bashy team setup` and approve the new preview", planID, rec.PlanID)
	}
	for _, seat := range rec.Seats {
		if seat.Role == "assistant" && seat.Action == ActionApply && seat.Member != r.Assistant && len(r.Holds) != 0 {
			return SetupRecord{}, refuse("bashy team show", "assistant has an active hold")
		}
	}
	originalRoles := make(map[string]Role, len(r.Roles))
	for label, role := range r.Roles {
		originalRoles[label] = role
	}
	undo := SetupUndoRecord{ID: newSetupUndoID(now), At: now.UTC(), Actor: actor.name, PlanID: planID, Existed: map[string]bool{}, Before: map[string]Role{}, After: map[string]Role{}}
	for _, s := range rec.Seats {
		if s.Action != ActionApply {
			continue
		}
		if s.Role == "assistant" {
			if s.Member == r.Assistant {
				continue
			}
			// Active temporary holds carry independent state; do not discard them.
			if len(r.Holds) != 0 {
				return SetupRecord{}, refuse("bashy team show", "assistant has an active hold")
			}
			undo.AssistantTouched, undo.AssistantBefore = true, r.Assistant
			m := mutation{verb: "assign", role: Role{Label: "assistant"}, flags: setupFlags("", s.Member), actor: actor}
			if err := setupMutation(&r, now, m); err != nil {
				return SetupRecord{}, err
			}
			undo.AssistantAfter = r.Assistant
			continue
		}
		if !isSetupManagedLabel(s.Role) {
			continue
		}
		before, exists := r.Roles[s.Role]
		if exists && before.Holder == s.Member && before.Scope == "host" && before.ReportsTo == setupParent[s.Role] {
			continue
		}
		undo.Touched = append(undo.Touched, s.Role)
		undo.Existed[s.Role] = exists
		if exists {
			undo.Before[s.Role] = before
		}
		verb := "add"
		if exists {
			verb = "set"
		}
		m := mutation{verb: verb, role: Role{Label: s.Role}, flags: setupFlags(setupParent[s.Role], ""), actor: actor}
		if err := setupMutation(&r, now, m); err != nil {
			return SetupRecord{}, err
		}
		m = mutation{verb: "assign", role: Role{Label: s.Role}, flags: setupFlags("", s.Member), actor: actor}
		if err := setupMutation(&r, now, m); err != nil {
			return SetupRecord{}, err
		}
		undo.After[s.Role] = r.Roles[s.Role]
	}
	if len(undo.Touched) == 0 && !undo.AssistantTouched {
		rec.Status = StatusUnchanged
		return rec, nil
	}
	touched := make(map[string]bool, len(undo.Touched))
	for _, label := range undo.Touched {
		touched[label] = true
	}
	undo.OutsideDependencies = make(map[string]Role)
	for label, role := range originalRoles {
		if !touched[label] && touched[role.ReportsTo] {
			undo.OutsideDependencies[label] = role
		}
	}
	for _, label := range setupRoleOrder {
		if role, ok := r.Roles[label]; ok {
			undo.After[label] = role
		}
	}
	undo.AfterAssistant = r.Assistant
	saved := rec
	undo.Result = &saved
	r.SetupUndo = append(r.SetupUndo, undo)
	r.LastChange = &teamChange{Verb: "setup", Author: actor.name, Channel: actor.channel}
	if err := setupSave(path, r); err != nil {
		return SetupRecord{}, err
	}
	rec.Status, rec.UndoID = StatusApplied, undo.ID
	return rec, nil
}

func UndoSetup(actor caller, undoID string) (SetupRecord, error) {
	if err := requireSetupPerson(actor); err != nil {
		return SetupRecord{}, err
	}
	undoID = strings.TrimSpace(undoID)
	if undoID == "" {
		return SetupRecord{}, refuse("bashy team setup --undo ID --apply", "undo requires an id from a previous apply")
	}
	path, err := storePath()
	if err != nil {
		return SetupRecord{}, err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return SetupRecord{}, err
	}
	lock, err := lockfile.Acquire(path+".lock", lockfile.Holder{Intent: "undo team setup"})
	if err != nil {
		return SetupRecord{}, err
	}
	defer lock.Release()
	r, err := load(path)
	if err != nil {
		return SetupRecord{}, err
	}
	idx := -1
	for i, u := range r.SetupUndo {
		if u.ID == undoID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return SetupRecord{}, refuse("bashy team setup", "unknown or already-superseded undo id %q", undoID)
	}
	undo := r.SetupUndo[idx]
	if undo.Used {
		return SetupRecord{}, refuse("bashy team setup", "undo id %q was already used", undoID)
	}
	touched := map[string]bool{}
	for _, label := range undo.Touched {
		touched[label] = true
	}
	for label, before := range undo.OutsideDependencies {
		if live, ok := r.Roles[label]; !ok || !reflect.DeepEqual(live, before) {
			return SetupRecord{}, refuse("bashy team show", "%s dependent role changed since apply (conflict)", label)
		}
	}
	for _, label := range undo.Touched {
		live, ok := r.Roles[label]
		if !ok || !reflect.DeepEqual(live, undo.After[label]) {
			return SetupRecord{}, refuse("bashy team show", "%s changed since apply (conflict)", label)
		}
		for other, role := range r.Roles {
			if role.ReportsTo == label && !touched[other] && !reflect.DeepEqual(role, undo.OutsideDependencies[other]) {
				return SetupRecord{}, refuse("bashy team show", "%s has a dependent role %q (conflict)", label, other)
			}
		}
	}
	if undo.AssistantTouched && (r.Assistant != undo.AssistantAfter || len(r.Holds) != 0) {
		return SetupRecord{}, refuse("bashy team show", "assistant changed since apply (conflict)")
	}
	for _, label := range undo.Touched {
		if undo.Existed[label] {
			r.Roles[label] = undo.Before[label]
		} else {
			delete(r.Roles, label)
		}
	}
	if undo.AssistantTouched {
		r.Assistant = undo.AssistantBefore
	}
	now := time.Now()
	g, err := setupGraph(r, now)
	if err != nil {
		return SetupRecord{}, err
	}
	if err := g.validate(r, mutation{actor: actor}); err != nil {
		return SetupRecord{}, err
	}
	r.SetupUndo[idx].Used = true
	r.LastChange = &teamChange{Verb: "undo setup", Author: actor.name, Channel: actor.channel}
	if err := setupSave(path, r); err != nil {
		return SetupRecord{}, err
	}
	return SetupRecord{Version: SetupSchema, Status: StatusUndone, Seats: []SetupSeat{}, Warnings: []string{}, NextSteps: []string{}, Evidence: []EvidenceRef{}}, nil
}

func isSetupManagedLabel(label string) bool {
	for _, r := range setupRoleOrder {
		if r == label {
			return true
		}
	}
	return false
}
