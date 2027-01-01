// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package shape

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/qiangli/yoke/pkg/shape/state"
)

type autoFixture struct {
	s       Service
	caller  Caller
	from    string
	v       *testVerifier
	a       *testActivator
	notices []Notice
	undone  []string
	level   string
}

func newAutoFixture(t *testing.T, level string, effects ...string) *autoFixture {
	t.Helper()
	s, c, from, v, a := testService(t)
	f := &autoFixture{s: s, caller: c, from: from, v: v, a: a, level: level}
	f.s.Options.Notify = func(_ context.Context, n Notice) error { f.notices = append(f.notices, n); return nil }
	f.s.Options.Effects = func(context.Context, string, string) ([]string, error) { return effects, nil }
	f.s.Options.Undo = func(_ context.Context, _ Service, reason string) error {
		f.undone = append(f.undone, reason)
		return nil
	}
	// A real switch: the candidate's objects move into the live source and
	// the active revision follows, as the production activator does.
	f.a.run = func(req ActivateRequest) error {
		work, e := gogit.PlainOpen(req.CandidateDir)
		if e != nil {
			return e
		}
		live, e := gogit.PlainOpen(req.SourceDir)
		if e != nil {
			return e
		}
		iter, e := work.Storer.IterEncodedObjects(plumbing.AnyObject)
		if e != nil {
			return e
		}
		defer iter.Close()
		for {
			obj, e := iter.Next()
			if e == io.EOF {
				break
			}
			if e != nil {
				return e
			}
			if _, e = live.Storer.SetEncodedObject(obj); e != nil {
				return e
			}
		}
		st, e := state.OpenAt(s.Options.Home, req.App, req.Principal)
		if e != nil {
			return e
		}
		return st.SetActive(state.State{LastKnownGood: req.BaseRev}, req.CandidateRev, state.Switch{Repo: req.CandidateDir, Accepted: req.DatabaseAcceptance})
	}
	// The owner sets the level as a person.
	if level != "" {
		owner := Caller{Principal: "alice", Tier: "owner"}
		if err := f.s.SetLevel(owner, "", level); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// candidate makes a finished candidate with the level cleared, so the test
// can call AutoDecide itself; the level is restored after.
func (f *autoFixture) candidate(t *testing.T, kind string) Candidate {
	t.Helper()
	owner := Caller{Principal: "alice", Tier: "owner"}
	if f.level != "" {
		if err := f.s.SetLevel(owner, "", ""); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := f.s.SetLevel(owner, "", f.level); err != nil {
				t.Fatal(err)
			}
		}()
	}
	c, err := f.s.Import(context.Background(), f.caller, Wish{Request: "fix greeting", Source: Source{Kind: kind, Ref: "inc-1"}}, f.from)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAutoPassingCandidateActivatesAndIsReported(t *testing.T) {
	f := newAutoFixture(t, "auto", "read", "write")
	c := f.candidate(t, "incident")
	out, err := f.s.AutoDecide(context.Background(), c)
	if err != nil || out.Action != "activated" || out.Candidate.Status != Approved || f.a.calls != 1 {
		t.Fatalf("%+v %v calls=%d", out, err, f.a.calls)
	}
	if len(f.notices) != 1 || f.notices[0].Kind != "activated" || !strings.Contains(f.notices[0].Text, "undo") {
		t.Fatalf("notices = %+v", f.notices)
	}
	if a, ok, _ := state.ReadAutoActivation(f.s.Options.Home, "hello"); !ok || a.Rev != out.Candidate.Rev {
		t.Fatalf("activation record %+v", a)
	}
}

func TestAutoFailingCandidateWaitsOnce(t *testing.T) {
	f := newAutoFixture(t, "auto")
	if err := state.SetAuto(f.s.Options.Home, true); err != nil {
		t.Fatal(err)
	}
	f.v.pass = false
	c := f.candidate(t, "feed")
	for i := 0; i < 2; i++ {
		out, err := f.s.AutoDecide(context.Background(), c)
		if err != nil || out.Action != "waiting" || f.a.calls != 0 {
			t.Fatalf("%+v %v", out, err)
		}
		c = out.Candidate
	}
	if len(f.notices) != 1 || f.notices[0].Kind != "approval" || !strings.Contains(f.notices[0].Text, "verification") {
		t.Fatalf("want exactly one approval, got %+v", f.notices)
	}
}

func TestAutoOutOfEnvelopeWaits(t *testing.T) {
	for name, tc := range map[string]struct {
		kind    string
		effects []string
	}{
		"high-impact atom": {"incident", []string{"read", "spend"}},
		"unknown atom":     {"incident", []string{"teleport"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAutoFixture(t, "auto", tc.effects...)
			out, err := f.s.AutoDecide(context.Background(), f.candidate(t, tc.kind))
			if err != nil || out.Action != "waiting" || f.a.calls != 0 || len(f.notices) != 1 {
				t.Fatalf("%+v %v calls=%d notices=%+v", out, err, f.a.calls, f.notices)
			}
		})
	}
}

func TestAutoMemberWishInScopeActivates(t *testing.T) {
	for _, kind := range []string{"", "human"} {
		f := newAutoFixture(t, "auto", "read")
		out, err := f.s.AutoDecide(context.Background(), f.candidate(t, kind))
		if err != nil || out.Action != "activated" || f.a.calls != 1 {
			t.Fatalf("kind %q: %+v %v calls=%d", kind, out, err, f.a.calls)
		}
	}
}

func TestAutoObserveReportsOnly(t *testing.T) {
	f := newAutoFixture(t, "observe", "read")
	out, err := f.s.AutoDecide(context.Background(), f.candidate(t, "incident"))
	if err != nil || out.Action != "reported" || f.a.calls != 0 || len(f.notices) != 1 || f.notices[0].Kind != "proposal" {
		t.Fatalf("%+v %v %+v", out, err, f.notices)
	}
}

func TestAutoUnsetAndApproveAreUnchanged(t *testing.T) {
	for _, level := range []string{"", "approve"} {
		f := newAutoFixture(t, level, "read")
		out, err := f.s.AutoDecide(context.Background(), f.candidate(t, "incident"))
		if err != nil || out.Action != "none" || f.a.calls != 0 || len(f.notices) != 0 || f.v.calls != 0 {
			t.Fatalf("level %q: %+v %v calls=%d verify=%d", level, out, err, f.a.calls, f.v.calls)
		}
		// A person's approval still works exactly as before.
		c := out.Candidate
		if got, err := f.s.Approve(context.Background(), f.caller, c.ID); err != nil || got.Status != Approved {
			t.Fatalf("approve: %+v %v", got, err)
		}
	}
}

func TestAutoLevelOnlyByOwnerPerson(t *testing.T) {
	f := newAutoFixture(t, "")
	for _, c := range []Caller{
		{Principal: "alice"},                  // no owner tier: an agent acting for alice
		{Principal: "alice", Tier: "member"},  // other tier
		{Principal: "mallory", Tier: "owner"}, // not the owner
		{Principal: "alice", Actor: "agent", Tier: "agent"},
	} {
		f.s.App.Owner = "alice"
		if err := f.s.SetLevel(c, "", "auto"); !errors.Is(err, ErrLevel) {
			t.Fatalf("%+v: err = %v", c, err)
		}
	}
	if err := f.s.SetLevel(Caller{Principal: "alice", Tier: "owner"}, "", "bogus"); err == nil {
		t.Fatal("bogus level accepted")
	}
}

func TestAutoLevelPerUserOverridesApp(t *testing.T) {
	f := newAutoFixture(t, "auto", "read")
	if err := f.s.SetLevel(Caller{Principal: "alice", Tier: "owner"}, "alice", "approve"); err != nil {
		t.Fatal(err)
	}
	out, err := f.s.AutoDecide(context.Background(), f.candidate(t, "incident"))
	if err != nil || out.Action != "none" || f.a.calls != 0 {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestAutoIncidentUndoesActivation(t *testing.T) {
	f := newAutoFixture(t, "auto", "read")
	out, err := f.s.AutoDecide(context.Background(), f.candidate(t, "incident"))
	if err != nil || out.Action != "activated" {
		t.Fatalf("%+v %v", out, err)
	}
	o, err := f.s.AutoIncident(context.Background(), "inc-9")
	if err != nil || o.Action != "undone" || len(f.undone) != 1 || !strings.Contains(f.undone[0], "inc-9") {
		t.Fatalf("%+v %v %v", o, err, f.undone)
	}
	// Once only, and the owner is told.
	if o, _ = f.s.AutoIncident(context.Background(), "inc-10"); o.Action != "none" || len(f.undone) != 1 {
		t.Fatalf("second incident: %+v", o)
	}
	last := f.notices[len(f.notices)-1]
	if last.Kind != "undone" || !strings.Contains(last.Text, "inc-9") {
		t.Fatalf("notices = %+v", f.notices)
	}
	var sawUndo bool
	log, _ := state.ReadAutoLog(f.s.Options.Home)
	for _, d := range log {
		sawUndo = sawUndo || d.Event == "undo" && d.Ref == "inc-9"
	}
	if !sawUndo {
		t.Fatalf("no undo record in %+v", log)
	}
}

// The callers are wired: finishing a candidate at auto activates it with no
// separate AutoDecide call, and a later incident wish undoes it first.
func TestAutoWiredIntoIntakeAndIncident(t *testing.T) {
	f := newAutoFixture(t, "auto", "read")
	c, err := f.s.Import(context.Background(), f.caller, Wish{Request: "fix greeting", Source: Source{Kind: "human"}}, f.from)
	if err != nil || c.Status != Approved || f.a.calls != 1 {
		t.Fatalf("%+v %v calls=%d", c.Status, err, f.a.calls)
	}
	f.s.autoIncident(context.Background(), Wish{Request: "greeting broke", Source: Source{Kind: "incident", Ref: "inc-7"}})
	if len(f.undone) != 1 || !strings.Contains(f.undone[0], "inc-7") {
		t.Fatalf("undone = %v", f.undone)
	}
}

func TestNoLevelImportIsUnchanged(t *testing.T) {
	f := newAutoFixture(t, "")
	c, err := f.s.Import(context.Background(), f.caller, Wish{Request: "fix greeting"}, f.from)
	if err != nil || c.Status != Ready || f.a.calls != 0 || len(f.notices) != 0 || f.v.calls != 0 {
		t.Fatalf("%v %v calls=%d notices=%v", c.Status, err, f.a.calls, f.notices)
	}
}

func TestVerifyAppliesAutonomyToReadyCandidate(t *testing.T) {
	ctx := context.Background()
	t.Run("passing", func(t *testing.T) {
		f := newAutoFixture(t, LevelAuto, "read")
		c := f.candidate(t, "human")
		got, err := f.s.Verify(ctx, f.caller, c.ID)
		if err != nil || got.Status != Approved || f.a.calls != 1 || len(f.notices) != 1 {
			t.Fatalf("verify = %+v, err = %v, activations = %d, notices = %+v", got, err, f.a.calls, f.notices)
		}
	})
	t.Run("failed verification", func(t *testing.T) {
		f := newAutoFixture(t, LevelAuto, "read")
		c := f.candidate(t, "human")
		f.v.pass = false
		for range 2 {
			got, err := f.s.Verify(ctx, f.caller, c.ID)
			if !errors.Is(err, ErrVerification) || got.Status != Ready || got.AutoWaiting == "" {
				t.Fatalf("verify = %+v, err = %v", got, err)
			}
		}
		if f.a.calls != 0 || len(f.notices) != 1 || f.notices[0].Kind != "approval" {
			t.Fatalf("activations = %d, notices = %+v", f.a.calls, f.notices)
		}
	})
}

func TestChangeLevelWideningNeedsConfirmedDigest(t *testing.T) {
	f := newAutoFixture(t, "", "read")
	f.s.App.Owner = "alice"
	owner := Caller{Principal: "alice", Tier: "owner"}
	ctx := context.Background()
	var raised []LevelConfirm
	state := ConfirmPending
	f.s.Options.Confirm = func(_ context.Context, c LevelConfirm) (string, error) {
		raised = append(raised, c)
		return state, nil
	}
	lvl := func() string { l, _ := f.s.Level(Candidate{}); return l }

	// Widening to auto: waits, nothing changes, requester is the owner.
	got, err := f.s.ChangeLevel(ctx, owner, "", "auto")
	if err != nil || !got.Waiting || got.Applied || lvl() != "" {
		t.Fatalf("%+v %v level=%q", got, err, lvl())
	}
	if len(raised) != 1 || raised[0].Owner != "alice" || raised[0].Digest == "" || raised[0].Digest != got.Digest {
		t.Fatalf("%+v", raised)
	}
	// The digest is bound to app, user and level.
	if levelDigest("a", "", "auto") == levelDigest("a", "bob", "auto") || levelDigest("a", "", "auto") == levelDigest("b", "", "auto") {
		t.Fatal("digest does not bind scope")
	}
	// A refusal keeps the level and says so.
	state = ConfirmDenied
	if _, err = f.s.ChangeLevel(ctx, owner, "", "auto"); err == nil || lvl() != "" {
		t.Fatalf("denied applied: %v %q", err, lvl())
	}
	// The same call after an allow applies it.
	state = ConfirmAllowed
	if got, err = f.s.ChangeLevel(ctx, owner, "", "auto"); err != nil || !got.Applied || lvl() != "auto" {
		t.Fatalf("%+v %v %q", got, err, lvl())
	}
	// Narrowing is immediate and asks nobody.
	n := len(raised)
	if got, err = f.s.ChangeLevel(ctx, owner, "", "observe"); err != nil || !got.Applied || lvl() != "observe" || len(raised) != n {
		t.Fatalf("%+v %v %q", got, err, lvl())
	}
	// A non-owner tier never reaches the confirmation.
	if _, err = f.s.ChangeLevel(ctx, Caller{Principal: "alice", Tier: "agent"}, "", "auto"); !errors.Is(err, ErrLevel) {
		t.Fatalf("err = %v", err)
	}
	// With no confirmation route a widening is refused, never applied.
	f.s.Options.Confirm = nil
	if _, err = f.s.ChangeLevel(ctx, owner, "", "auto"); err == nil || lvl() != "observe" {
		t.Fatalf("unconfirmed widening: %v %q", err, lvl())
	}
}
