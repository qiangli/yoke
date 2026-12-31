package team

import (
	"fmt"
	"os"
	"path/filepath"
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
	ID               string          `json:"id"`
	At               time.Time       `json:"at"`
	Actor            string          `json:"actor"`
	PlanID           string          `json:"plan_id"`
	Touched          []string        `json:"touched,omitempty"`
	Existed          map[string]bool `json:"existed,omitempty"`
	Before           map[string]Role `json:"before,omitempty"`
	After            map[string]Role `json:"after,omitempty"`
	AssistantTouched bool            `json:"assistant_touched,omitempty"`
	AssistantBefore  string          `json:"assistant_before,omitempty"`
	AssistantAfter   string          `json:"assistant_after,omitempty"`
	Used             bool            `json:"used,omitempty"`
}

var setupUndoSeq int64

func newSetupUndoID(now time.Time) string {
	setupUndoSeq++
	return fmt.Sprintf("setup-%s-%d", strconv.FormatInt(now.UnixNano(), 36), setupUndoSeq)
}

// currentSetupSnapshot reads supervisor/manager/builder and the assistant
// holder without taking the write lock, for comparison and for the undo
// record's before/after values. Each actual write still goes through
// update(), which re-validates the live roster under its own lock, so a
// stale read here cannot corrupt anything — it can only make ApplySetup
// decide (wrongly, harmlessly) that a write is needed when it was already
// done, which update() then turns into a no-op.
func currentSetupSnapshot(path string) (map[string]Role, map[string]bool, string, error) {
	r, err := load(path)
	if err != nil {
		return nil, nil, "", err
	}
	roles := map[string]Role{}
	existed := map[string]bool{}
	for _, role := range setupRoleOrder {
		if rl, ok := r.Roles[role]; ok {
			roles[role], existed[role] = rl, true
		}
	}
	return roles, existed, r.Assistant, nil
}

// proposalMatchesCurrent reports whether the proposal's seats are already
// exactly the live state, so a repeated or identical apply does nothing.
func proposalMatchesCurrent(rec SetupRecord, current map[string]Role, existed map[string]bool, assistant string) bool {
	for _, s := range rec.Seats {
		switch s.Role {
		case "supervisor", "manager", "builder":
			if s.Action != ActionApply {
				continue
			}
			rl, ok := existed[s.Role], current[s.Role]
			if !rl {
				return false
			}
			if ok.Holder != s.Member || ok.ReportsTo != setupParent[s.Role] {
				return false
			}
		case "assistant":
			if s.Action == ActionApply && assistant != s.Member {
				return false
			}
		}
	}
	return true
}

func setupRoleAssign(path string, actor caller, label, parent, holder string) error {
	parentFlags := pflag.NewFlagSet(label, pflag.ContinueOnError)
	parentFlags.String("reports-to", parent, "")
	parentFlags.String("scope", "host", "")
	_ = parentFlags.Set("reports-to", parent)
	_ = parentFlags.Set("scope", "host")
	cur, err := load(path)
	if err != nil {
		return err
	}
	verb := "add"
	if _, ok := cur.Roles[label]; ok {
		verb = "set"
	}
	change := mutation{verb: verb, role: Role{Label: label}, flags: parentFlags, actor: actor}
	if _, err := update(path, func(r *roster, g graph) (mutation, error) {
		return change.apply(r, g)
	}); err != nil {
		return err
	}
	if holder == "" {
		return nil
	}
	cur, err = load(path)
	if err != nil {
		return err
	}
	if cur.Roles[label].Holder == holder {
		return nil
	}
	assignFlags := pflag.NewFlagSet("assign", pflag.ContinueOnError)
	assignFlags.String("to", holder, "")
	_ = assignFlags.Set("to", holder)
	achange := mutation{verb: "assign", role: Role{Label: label}, flags: assignFlags, actor: actor}
	_, err = update(path, func(r *roster, g graph) (mutation, error) {
		return achange.apply(r, g)
	})
	return err
}

func appendSetupUndo(path string, rec SetupUndoRecord) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := lockfile.Acquire(path+".lock", lockfile.Holder{Intent: "record team setup undo"})
	if err != nil {
		return err
	}
	defer lock.Release()
	r, err := load(path)
	if err != nil {
		return err
	}
	r.SetupUndo = append(r.SetupUndo, rec)
	return save(path, r)
}

// ApplySetup applies the proposal recorded under planID: custom supervisor,
// manager and builder roles under steward, and the assistant seat through
// the existing team-assign-assistant path. It requires the exact plan a
// person approved: a fresh proposal is recomputed first and refused if it no
// longer matches (stale consent — the fleet or team graph moved since the
// preview was shown). An identical apply does nothing. Steward is advice
// only and is never written here. The caller must already be authorized to
// write the team (see teamWriter).
func ApplySetup(actor caller, planID string) (SetupRecord, error) {
	if err := requireSetupPerson(actor); err != nil {
		return SetupRecord{}, err
	}
	planID = strings.TrimSpace(planID)
	if planID == "" {
		return SetupRecord{}, refuse("bashy team setup", "apply requires --plan-id from a current preview")
	}
	path, err := storePath()
	if err != nil {
		return SetupRecord{}, refuse("bashy inspect", "locate the Bashy home: %v", err)
	}
	g, err := loadGraph(time.Now())
	if err != nil {
		return SetupRecord{}, err
	}
	rec, err := buildSetupProposal(g, setupFleetCatalog())
	if err != nil {
		return SetupRecord{}, err
	}
	if rec.PlanID != planID {
		return SetupRecord{}, refuse("bashy team setup", "plan %s is stale (current proposal is %s); re-run `bashy team setup` and approve the new preview", planID, rec.PlanID)
	}
	current, existed, assistant, err := currentSetupSnapshot(path)
	if err != nil {
		return SetupRecord{}, err
	}
	if proposalMatchesCurrent(rec, current, existed, assistant) {
		rec.Status = StatusUnchanged
		return rec, nil
	}

	now := time.Now().UTC()
	undo := SetupUndoRecord{ID: newSetupUndoID(now), At: now, Actor: actor.name, PlanID: planID, Existed: map[string]bool{}, Before: map[string]Role{}, After: map[string]Role{}}
	var failures []error
	for _, s := range rec.Seats {
		if s.Role != "supervisor" && s.Role != "manager" && s.Role != "builder" {
			continue
		}
		if s.Action != ActionApply {
			continue
		}
		before, wasThere := current[s.Role], existed[s.Role]
		if err := setupRoleAssign(path, actor, s.Role, setupParent[s.Role], s.Member); err != nil {
			failures = append(failures, err)
			break // preserve the chain's order: a later role's parent depends on this one
		}
		undo.Touched = append(undo.Touched, s.Role)
		undo.Existed[s.Role] = wasThere
		if wasThere {
			undo.Before[s.Role] = before
		}
		if after, err := load(path); err == nil {
			undo.After[s.Role] = after.Roles[s.Role]
		}
	}
	appliedAssistant := false
	if len(failures) == 0 {
		for _, s := range rec.Seats {
			if s.Role == "assistant" && s.Action == ActionApply && s.Member != "" && s.Member != assistant {
				// Record touched/before only on success: an attempt that
				// fails changes nothing, so it must not look like a change
				// UndoSetup later has to reconcile.
				if _, err := assignAssistantFn(actor.name, s.Member); err != nil {
					failures = append(failures, err)
				} else {
					undo.AssistantTouched = true
					undo.AssistantBefore = assistant
					undo.AssistantAfter = s.Member
					appliedAssistant = true
				}
			}
		}
	}

	rec.Status = StatusApplied
	if len(failures) > 0 {
		rec.Status = StatusPartial
	}
	if len(undo.Touched) > 0 || appliedAssistant {
		if err := appendSetupUndo(path, undo); err != nil {
			failures = append(failures, err)
		} else {
			rec.UndoID = undo.ID
		}
	}
	if len(failures) > 0 {
		return rec, refuse("bashy team setup --undo "+rec.UndoID+" --apply", "team setup apply: %v", joinErrors(failures))
	}
	return rec, nil
}

func joinErrors(errs []error) error {
	if len(errs) == 1 {
		return errs[0]
	}
	msgs := make([]string, len(errs))
	for i, e := range errs {
		msgs[i] = e.Error()
	}
	return fmt.Errorf("%s", strings.Join(msgs, "; "))
}

// --- undo --------------------------------------------------------------

// UndoSetup restores the roles an ApplySetup touched, using the recorded
// undo id. Only a role that is still exactly what that apply left (no
// conflicting manual change, and — for a role ApplySetup created — no new
// role added reporting to it since) is restored; the rest are reported as
// skipped. The record is marked used once, so it cannot be replayed.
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
		return SetupRecord{}, refuse("bashy inspect", "locate the Bashy home: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return SetupRecord{}, err
	}
	lock, err := lockfile.Acquire(path+".lock", lockfile.Holder{Intent: "undo team setup"})
	if err != nil {
		return SetupRecord{}, err
	}
	r, err := load(path)
	if err != nil {
		lock.Release()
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
		lock.Release()
		return SetupRecord{}, refuse("bashy team setup", "unknown or already-superseded undo id %q", undoID)
	}
	undo := r.SetupUndo[idx]
	if undo.Used {
		lock.Release()
		return SetupRecord{}, refuse("bashy team setup", "undo id %q was already used", undoID)
	}
	r.SetupUndo[idx].Used = true
	if err := save(path, r); err != nil {
		lock.Release()
		return SetupRecord{}, err
	}
	lock.Release()

	rec := SetupRecord{Version: SetupSchema, Status: StatusUndone, Seats: []SetupSeat{}, Warnings: []string{}, NextSteps: []string{}, Evidence: []EvidenceRef{}}
	skipped := 0
	// Reverse of apply's order (supervisor, manager, builder): undo builder
	// first, then manager, then supervisor, so removing a role created by
	// this apply never reparents a child this same undo is about to touch —
	// it only ever reparents independent dependents, which is the conflict
	// undoRole checks for.
	for i := len(undo.Touched) - 1; i >= 0; i-- {
		label := undo.Touched[i]
		if err := undoRole(path, actor, label, undo); err != nil {
			rec.Warnings = append(rec.Warnings, fmt.Sprintf("%s: not restored: %v", label, err))
			skipped++
		}
	}
	if undo.AssistantTouched {
		if cur, display := CurrentAssistant(); cur == undo.AssistantAfter {
			if undo.AssistantBefore == "" {
				rec.Warnings = append(rec.Warnings, "assistant: left as is (no prior holder recorded to restore)")
			} else if _, err := assignAssistantFn(actor.name, undo.AssistantBefore); err != nil {
				rec.Warnings = append(rec.Warnings, fmt.Sprintf("assistant: not restored: %v", err))
				skipped++
			}
			_ = display
		} else {
			rec.Warnings = append(rec.Warnings, "assistant: not restored: holder changed since apply (conflict)")
			skipped++
		}
	}
	if skipped > 0 {
		rec.Status = StatusPartial
	}
	return rec, nil
}

// undoRole reverts one supervisor/manager/builder label to its before-apply
// value, refusing when the live state has drifted from what apply left (a
// manual reassignment) or gained a dependent this undo would otherwise orphan
// unexpectedly.
func undoRole(path string, actor caller, label string, undo SetupUndoRecord) error {
	g, err := loadGraph(time.Now())
	if err != nil {
		return err
	}
	live, ok := g[label]
	after := undo.After[label]
	if !ok || live.Holder != after.Holder || live.ReportsTo != after.ReportsTo {
		return fmt.Errorf("changed since apply (conflict)")
	}
	for other, entry := range g {
		if other == label {
			continue
		}
		if entry.ReportsTo == label && !isSetupManagedLabel(other) {
			return fmt.Errorf("has a dependent role %q added since apply (conflict)", other)
		}
	}
	if !undo.Existed[label] {
		change := mutation{verb: "rm", role: Role{Label: label}, flags: pflag.NewFlagSet("rm", pflag.ContinueOnError), actor: actor}
		_, err := update(path, func(r *roster, g graph) (mutation, error) { return change.apply(r, g) })
		return err
	}
	before := undo.Before[label]
	flags := pflag.NewFlagSet("set", pflag.ContinueOnError)
	flags.String("reports-to", before.ReportsTo, "")
	flags.String("scope", before.Scope, "")
	_ = flags.Set("reports-to", before.ReportsTo)
	_ = flags.Set("scope", before.Scope)
	change := mutation{verb: "set", role: Role{Label: label}, flags: flags, actor: actor}
	if _, err := update(path, func(r *roster, g graph) (mutation, error) { return change.apply(r, g) }); err != nil {
		return err
	}
	if before.Holder == after.Holder {
		return nil
	}
	verb := "assign"
	assignFlags := pflag.NewFlagSet(verb, pflag.ContinueOnError)
	if before.Holder == "" {
		verb = "vacate"
	} else {
		assignFlags.String("to", before.Holder, "")
		_ = assignFlags.Set("to", before.Holder)
	}
	achange := mutation{verb: verb, role: Role{Label: label}, flags: assignFlags, actor: actor}
	_, err = update(path, func(r *roster, g graph) (mutation, error) { return achange.apply(r, g) })
	return err
}

func isSetupManagedLabel(label string) bool {
	for _, r := range setupRoleOrder {
		if r == label {
			return true
		}
	}
	return false
}
