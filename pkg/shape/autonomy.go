// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package shape

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/core/atlas"
	shapestate "github.com/qiangli/yoke/pkg/shape/state"
	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
	"github.com/qiangli/yoke/pkg/src"
)

// Autonomy level of a shaped app (Sprint 767 D9). The level is read in one
// place, AutoDecide, and is deterministic: no model, no second effect list
// and no policy engine. Unset reads as today's behaviour.
const (
	LevelObserve = "observe" // report a proposed change; activate nothing
	LevelApprove = "approve" // today: a person approves
	LevelAuto    = "auto"    // activate a passing in-envelope candidate
)

// ErrLevel refuses a level change nobody with the owner's authority asked for.
var ErrLevel = errors.New("shape: only the app owner may set the autonomy level")

// Notice is what the owner is told, in plain words.
type Notice struct {
	Kind      string // "proposal", "activated", "approval" or "undone"
	App       string
	Candidate string
	Text      string
}

// AutoOutcome says what AutoDecide did with one candidate.
type AutoOutcome struct {
	Level string
	// Action is "none" (level unset or approve: unchanged), "reported"
	// (observe), "activated", "waiting" (one approval raised for a person) or
	// "undone".
	Action    string
	Candidate Candidate
	Text      string // the plain-words report
}

// highImpact are the atoms a person always decides (destroy, spend, cred,
// priv); an atom outside the shipped vocabulary fails closed the same way.
func highImpact(effects []string) []string {
	known := atlas.Effects()
	var out []string
	for _, e := range effects {
		switch e {
		case atlas.EffDestroy, atlas.EffSpend, atlas.EffCred, atlas.EffPriv:
			out = append(out, e)
		default:
			if !slices.Contains(known, e) {
				out = append(out, e)
			}
		}
	}
	return out
}

func validLevel(l string) bool {
	return l == LevelObserve || l == LevelApprove || l == LevelAuto || l == ""
}

// SetLevel sets the level for user (empty: the whole app); an empty level
// clears it. Only the app owner as a person may call it: the caller must
// carry the owner tier, so a delegated agent never raises its own level.
// Every change is a decision-log line.
func (s Service) SetLevel(caller Caller, user, level string) error {
	if !validLevel(level) {
		return fmt.Errorf("shape: unknown autonomy level %q (observe, approve or auto)", level)
	}
	if err := s.validate(caller); err != nil {
		return err
	}
	if strings.TrimSpace(caller.Tier) != "owner" || !s.canReviewSpec(caller, Candidate{Principal: caller.Principal}) {
		return ErrLevel
	}
	home, err := s.home()
	if err != nil {
		return err
	}
	by := strings.TrimSpace(caller.Principal)
	if err = shapestate.WriteAutonomy(home, shapestate.AutonomyLevel{App: s.App.Name, User: user, Level: level, By: by}); err != nil {
		return err
	}
	if level == "" {
		level = "unset"
	}
	s.writeDecision(shapestate.AutoDecision{Event: "level", Result: level, App: s.App.Name, Principal: by, By: by, Detail: user})
	return nil
}

// Confirmation states returned by Options.Confirm.
const (
	ConfirmAllowed = "allowed"
	ConfirmDenied  = "denied"
	ConfirmPending = "pending"
)

// LevelConfirm is the owner confirmation a widening of the level needs. The
// Digest binds it to this app, this user and this level, so an answer for
// anything else never applies.
type LevelConfirm struct {
	App, User, Level, Owner, Digest, Prompt string
	Argv                                    []string
}

// LevelChange is the result of ChangeLevel.
type LevelChange struct {
	Applied bool   // the level is now Level
	Waiting bool   // a confirmation was raised for the owner; nothing changed
	Digest  string // the digest the confirmation is bound to
	Level   string
	Text    string
}

// levelDigest binds a confirmation to app, user and level (length-prefixed,
// so no field can alias another).
func levelDigest(app, user, level string) string {
	var b strings.Builder
	for _, p := range []string{"shape-autonomy", strings.ToLower(app), strings.ToLower(user), level} {
		fmt.Fprintf(&b, "%d:%s;", len(p), p)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// ChangeLevel is the remote (gateway or site) path to SetLevel. Narrowing,
// or moving anywhere but to auto, applies at once. Widening to auto removes a
// human step, so it first raises a digest-bound confirmation the owner
// answers; the same call repeated after an allow applies it. The local owner
// verb calls SetLevel directly and is unaffected.
func (s Service) ChangeLevel(ctx context.Context, caller Caller, user, level string) (LevelChange, error) {
	out := LevelChange{Level: level}
	if err := s.preflightLevel(caller, level); err != nil {
		return out, err
	}
	current, err := s.Level(Candidate{RepresentedUser: user})
	if err != nil {
		return out, err
	}
	if level != LevelAuto || current == LevelAuto {
		if err = s.SetLevel(caller, user, level); err != nil {
			return out, err
		}
		out.Applied = true
		return out, nil
	}
	if s.Options.Confirm == nil {
		return out, errors.New("shape: widening the autonomy level needs the owner's confirmation, and none is available here; use `bashy shape autonomy` on the host")
	}
	owner := strings.TrimSpace(caller.Principal)
	out.Digest = levelDigest(s.App.Name, user, level)
	argv := []string{"shape", "autonomy", s.App.Name, level}
	if user != "" {
		argv = append(argv, "--for", user)
	}
	scope := "the whole app"
	if user != "" {
		scope = "for " + user
	}
	st, err := s.Options.Confirm(ctx, LevelConfirm{App: s.App.Name, User: user, Level: level, Owner: owner, Digest: out.Digest, Argv: argv,
		Prompt: fmt.Sprintf("%s: allow changes that pass every check to go live without asking you (%s)? Approve to turn auto on, or reject.", s.App.Name, scope)})
	if err != nil {
		return out, err
	}
	switch st {
	case ConfirmAllowed:
		if err = s.SetLevel(caller, user, level); err != nil {
			return out, err
		}
		s.writeDecision(shapestate.AutoDecision{Event: "level", Result: "confirmed", App: s.App.Name, Principal: owner, By: owner, Detail: out.Digest})
		out.Applied = true
	case ConfirmDenied:
		s.writeDecision(shapestate.AutoDecision{Event: "level", Result: "denied", App: s.App.Name, Principal: owner, By: owner, Detail: out.Digest})
		return out, errors.New("shape: the owner refused the autonomy level change")
	default:
		out.Waiting = true
		out.Text = fmt.Sprintf("%s: autonomy auto is waiting for the owner's approval. Nothing was changed.", s.App.Name)
	}
	return out, nil
}

func (s Service) preflightLevel(caller Caller, level string) error {
	if !validLevel(level) {
		return fmt.Errorf("shape: unknown autonomy level %q (observe, approve or auto)", level)
	}
	if err := s.validate(caller); err != nil {
		return err
	}
	if strings.TrimSpace(caller.Tier) != "owner" || !s.canReviewSpec(caller, Candidate{Principal: caller.Principal}) {
		return ErrLevel
	}
	return nil
}

// Level reports the level in force for c's represented user: the user's own,
// else the app's, else "". A damaged file is an error, and callers treat it
// as no authority to act.
func (s Service) Level(c Candidate) (string, error) {
	home, err := s.home()
	if err != nil {
		return "", err
	}
	l, ok, err := shapestate.ReadAutonomy(home, s.App.Name, c.RepresentedUser)
	if err != nil || !ok {
		return "", err
	}
	return l.Level, nil
}

func (s Service) notify(ctx context.Context, n Notice) {
	n.App = s.App.Name
	if s.Options.Notify == nil {
		return
	}
	if err := s.Options.Notify(ctx, n); err != nil {
		s.writeDecision(shapestate.AutoDecision{Event: "notify", Result: "failed", App: s.App.Name, Candidate: n.Candidate, Detail: err.Error()})
	}
}

func (s Service) candidateEffects(ctx context.Context, c Candidate, dir string) ([]string, error) {
	work := filepath.Join(dir, "work")
	if s.Options.Effects != nil {
		return s.Options.Effects(ctx, work, c.Rev)
	}
	var effects []string
	err := withVerifyHead(work, c.Rev, func() error {
		contract, e := shapeverify.UnitReader{}.ReadContract(work)
		effects = contract.Effects
		return e
	})
	return effects, err
}

// waiting raises the one plain-words approval for c, once.
func (s Service) waiting(ctx context.Context, c Candidate, why string) (AutoOutcome, error) {
	text := fmt.Sprintf("%s: a change for %s needs your approval (%s). Nothing was changed. Approve it to activate, or reject it.", s.App.Name, OneLine(c.Request), why) + s.buildNote(c)
	if c.AutoWaiting == "" {
		if _, d, e := s.load(s.autoLoadPrincipal(c), c.ID); e == nil {
			c.AutoWaiting = why
			_ = SaveCandidate(d, c)
		}
		s.LogDecision(c, "autonomy", "waiting", joinDetail(c.ID, why))
		s.notify(ctx, Notice{Kind: "approval", Candidate: c.ID, Text: text})
	}
	return AutoOutcome{Level: LevelAuto, Action: "waiting", Candidate: c, Text: text}, nil
}

func (s Service) autoLoadPrincipal(c Candidate) string {
	if s.Kind() == "web" {
		return s.candidateActivationPrincipal(c)
	}
	return c.Principal
}

// AutoDecide applies the autonomy level to one finished candidate. It is
// the only place the level is read. At approve and with no level set it does
// nothing, so behaviour is unchanged. At auto it activates, through the same
// verify-and-activate path a person's approval takes, a candidate that:
//   - is in scope (a member's wish, the field loop or an accepted suggestion);
//   - passes the trusted verifier (checks contract judged outside the
//     candidate, base effect cap, spec held fixed);
//   - declares no high-impact atom and changes no spec;
//   - gives the app no first build command.
//
// Anything else raises one approval and leaves the candidate as it is.
func (s Service) AutoDecide(ctx context.Context, c Candidate) (AutoOutcome, error) {
	return s.autoDecide(ctx, c, false)
}

func (s Service) autoDecide(ctx context.Context, c Candidate, justVerified bool) (AutoOutcome, error) {
	if c.Source.Kind == "genie" {
		return s.decideGenie(ctx, c)
	}
	if s.ProfilePage() != nil || c.Source.Kind == "redo" {
		return AutoOutcome{Action: "none", Candidate: c}, nil
	}
	level, err := s.Level(c)
	if err != nil {
		// A damaged level file is no authority to act: behave as approve.
		s.writeDecision(shapestate.AutoDecision{Event: "autonomy", Result: "refused", App: s.App.Name, Candidate: c.ID, Detail: err.Error()})
		return AutoOutcome{Action: "none", Candidate: c}, err
	}
	out := AutoOutcome{Level: level, Action: "none", Candidate: c}
	// Filed requests need human review, and incident repairs must finish
	// their replay and release checks in the repair workflow.
	if s.isBashy() || c.Kind == KindRequest || c.Kind == KindRepair || (c.Status != Ready && c.Status != Verified) {
		return out, nil
	}
	switch level {
	case LevelObserve:
		if c.AutoWaiting == "" {
			if _, d, e := s.load(s.autoLoadPrincipal(c), c.ID); e == nil {
				c.AutoWaiting = LevelObserve
				_ = SaveCandidate(d, c)
			}
			text := fmt.Sprintf("%s: proposed change — %s. Nothing was activated (observe). Approve it to activate.", s.App.Name, OneLine(c.Request)) + s.buildNote(c)
			s.LogDecision(c, "autonomy", "observed", c.ID)
			s.notify(ctx, Notice{Kind: "proposal", Candidate: c.ID, Text: text})
			out.Text = text
		}
		out.Action, out.Candidate = "reported", c
		return out, nil
	case LevelAuto:
	default:
		return out, nil
	}

	// Owner 2026-12-02: a member's in-scope wish qualifies at auto. An
	// out-of-scope wish never reaches here (it is filed as a request, not a
	// ready candidate), so the envelope below is the whole gate.
	caller := Caller{Principal: s.autoLoadPrincipal(c), Actor: "autonomy", RepresentedUser: c.RepresentedUser, Tier: "owner"}
	if !justVerified {
		c, err = s.verifyCandidate(ctx, caller, c.ID)
		if err != nil && !errors.Is(err, ErrVerification) {
			return out, err
		}
	}
	if c.Verdict == nil || !c.Verdict.Pass {
		why := "it did not pass verification"
		if c.Verdict != nil && c.Verdict.Detail != "" {
			why += ": " + OneLine(c.Verdict.Detail)
		}
		return s.waiting(ctx, c, why)
	}
	if c.Verdict.SpecFrom != "" || c.Verdict.SpecChange != "" {
		return s.waiting(ctx, c, "it changes the app's own checks")
	}
	_, dir, err := s.load(s.autoLoadPrincipal(c), c.ID)
	if err != nil {
		return out, err
	}
	wayOn := fmt.Sprintf("accept it with `bashy shape accept-db %s %s` or in the console before approving", shellWord(c.App), shellWord(c.ID))
	if dc, derr := s.CheckDatabaseActivation(s.candidateRepoDir(c, dir), c.BaseRev, c.Rev, nil, wayOn); derr != nil {
		if dc != nil {
			c.DatabaseChange = dc
			c.DatabaseScope = shapeverify.MigrationDetectionLimitation
			_ = SaveCandidate(dir, c)
			return s.waiting(ctx, c, dc.Message)
		}
		return s.waiting(ctx, c, "its database changes could not be checked")
	}
	effects, err := s.candidateEffects(ctx, c, dir)
	if err != nil {
		return s.waiting(ctx, c, "its effects could not be read")
	}
	if hi := highImpact(effects); len(hi) > 0 {
		return s.waiting(ctx, c, "it needs "+strings.Join(hi, ", ")+", which a person always decides")
	}
	// A first build command runs only after a person saw it; waiting adds the line.
	if line, blocked := s.BuildApproval(c); line+blocked != "" {
		return s.waiting(ctx, c, "a first build command is a person's decision")
	}
	approver := Caller{Principal: s.autoLoadPrincipal(c), Actor: "autonomy", RepresentedUser: c.RepresentedUser, Tier: "owner"}
	got, err := s.Approve(ctx, approver, c.ID)
	if err != nil {
		return out, err
	}
	if got.Status != Approved {
		return AutoOutcome{Level: level, Action: "reported", Candidate: got, Text: got.Why}, nil
	}
	if home, e := s.home(); e == nil {
		_ = shapestate.WriteAutoActivation(home, shapestate.AutoActivation{App: s.App.Name, Candidate: got.ID, Rev: got.Rev, Base: got.BaseRev, Line: s.candidateActivationPrincipal(got)})
	}
	text := fmt.Sprintf("%s: activated — %s. To undo, return to the previous version (%s); a later incident will also undo it.", s.App.Name, OneLine(got.Request), shortRev(got.BaseRev))
	s.LogDecision(got, "autonomy", "activated", joinDetail(got.ID, "level auto"))
	s.notify(ctx, Notice{Kind: "activated", Candidate: got.ID, Text: text})
	return AutoOutcome{Level: level, Action: "activated", Candidate: got, Text: text}, nil
}

// AutoIncident is the safe stop: an incident raised after an unattended
// activation undoes that activation first, and is investigated after. An
// incident while some other version is active, or with no unattended
// activation on record, changes nothing.
func (s Service) AutoIncident(ctx context.Context, incident string) (AutoOutcome, error) {
	out := AutoOutcome{Action: "none"}
	home, err := s.home()
	if err != nil {
		return out, err
	}
	a, ok, err := shapestate.ReadAutoActivation(home, s.App.Name)
	if err != nil || !ok || a.Undone {
		return out, err
	}
	active, err := s.active(a.Line)
	if err != nil || active != a.Rev {
		return out, err
	}
	reason := "incident " + incident + " after unattended activation of " + a.Candidate
	if err = s.undoActive(ctx, a.Line, reason); err != nil {
		s.writeDecision(shapestate.AutoDecision{Event: "undo", Result: "failed", App: s.App.Name, Candidate: a.Candidate, Rev: a.Rev, Ref: incident, Source: "incident", Detail: err.Error()})
		return out, err
	}
	a.Undone = true
	if err = shapestate.WriteAutoActivation(home, a); err != nil {
		return out, err
	}
	s.writeDecision(shapestate.AutoDecision{Event: "undo", Result: "incident", App: s.App.Name, Candidate: a.Candidate, Rev: a.Rev, Base: a.Base, Ref: incident, Source: "incident", Detail: reason})
	text := fmt.Sprintf("%s: the change activated without you (%s) was undone because incident %s followed it. The app is back on %s. The incident is recorded for investigation.", s.App.Name, shortRev(a.Rev), incident, shortRev(a.Base))
	s.notify(ctx, Notice{Kind: "undone", Candidate: a.Candidate, Text: text})
	return AutoOutcome{Action: "undone", Text: text}, nil
}

func (s Service) undoActive(ctx context.Context, line, reason string) error {
	if s.Options.Undo != nil {
		return s.Options.Undo(ctx, s, reason)
	}
	if s.Kind() != "web" {
		_, err := s.HostUndoWithReason(ctx, Caller{Principal: HostPrincipal, Actor: "autonomy", Tier: "owner"}, reason)
		return err
	}
	pv, ok := s.Options.Verifier.(interface{ VerifyRunner() shapeverify.Runner })
	if !ok {
		return errors.New("shape: this verifier cannot judge an undo")
	}
	home, err := s.home()
	if err != nil {
		return err
	}
	_, err = src.UndoSealed(ctx, home, s.App.Name, line, src.RestoreSealedOptions{Runner: pv.VerifyRunner(), Reason: reason})
	return err
}

// autoIncident is the safe stop at intake: an incident wish first undoes an
// unattended activation it may have caused, then is investigated as usual.
// With no level set nothing was activated unattended, so this does nothing.
func (s Service) autoIncident(ctx context.Context, w Wish) {
	if w.Source.Kind != "incident" || s.isBashy() || s.ProfilePage() != nil {
		return
	}
	if _, err := s.AutoIncident(ctx, w.Source.Ref); err != nil {
		slog.Warn("shape: incident undo failed", "app", s.App.Name, "err", err)
	}
}

// applyAutonomy keeps the saved result available if policy evaluation fails.
func (s Service) applyAutonomy(ctx context.Context, c Candidate, justVerified bool) Candidate {
	out, err := s.autoDecide(ctx, c, justVerified)
	if err != nil {
		slog.Warn("shape: autonomy decision failed", "app", s.App.Name, "candidate", c.ID, "err", err)
		return c
	}
	return out.Candidate
}
