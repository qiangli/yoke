package shape

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/weave"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

type testVerifier struct {
	pass  bool
	calls int
}

func (v *testVerifier) Verify(context.Context, VerifyRequest) (Verdict, error) {
	v.calls++
	return Verdict{Pass: v.pass, Evidence: "test-evidence"}, nil
}

type testActivator struct {
	calls int
	run   func(ActivateRequest) error
}

func (a *testActivator) Activate(_ context.Context, req ActivateRequest) error {
	a.calls++
	if a.run != nil {
		return a.run(req)
	}
	return nil
}
func testService(t *testing.T) (Service, Caller, string, *testVerifier, *testActivator) {
	t.Helper()
	return testServiceNamed(t, "hello")
}

func testServiceNamed(t *testing.T, name string) (Service, Caller, string, *testVerifier, *testActivator) {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, "src", "local", name)
	r, e := gogit.PlainInit(dir, false)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "index.html"), []byte("Hello, World!"), 0600); e != nil {
		t.Fatal(e)
	}
	wt, _ := r.Worktree()
	wt.Add("index.html")
	if _, e = wt.Commit("base", &gogit.CommitOptions{Author: &object.Signature{Name: "fixture", Email: "fixture@example.invalid", When: time.Now()}}); e != nil {
		t.Fatal(e)
	}
	v := &testVerifier{pass: true}
	a := &testActivator{}
	s := Service{App: App{Name: name, SourceDir: dir}, Options: Options{Home: home, Verifier: v, Activator: a}}
	input := t.TempDir()
	os.WriteFile(filepath.Join(input, "index.html"), []byte("Hello, Shaping!"), 0600)
	return s, Caller{Principal: "alice", Actor: "tester", RepresentedUser: "alice"}, input, v, a
}
func TestServiceImportVerifyApprove(t *testing.T) {
	s, c, from, v, a := testService(t)
	ctx := context.Background()
	candidate, e := s.Import(ctx, c, Wish{Request: "change greeting"}, from)
	if e != nil {
		t.Fatal(e)
	}
	if candidate.Status != Ready {
		t.Fatal(candidate)
	}
	if b, _ := os.ReadFile(filepath.Join(from, "index.html")); string(b) != "Hello, Shaping!" {
		t.Fatal("source changed")
	}
	diff, e := s.Diff(ctx, c, candidate.ID)
	if e != nil || !strings.Contains(diff, "+Hello, Shaping!") {
		t.Fatalf("diff %q %v", diff, e)
	}
	if _, e = s.Verify(ctx, c, candidate.ID); e != nil {
		t.Fatal(e)
	}
	got, e := s.Approve(ctx, c, candidate.ID)
	if e != nil {
		t.Fatal(e)
	}
	if got.Status != Approved || v.calls != 2 || a.calls != 1 {
		t.Fatalf("%+v calls %d %d", got, v.calls, a.calls)
	}
	if _, e = s.Show(ctx, c, got.ID); e != nil {
		t.Fatal("approved identity lost", e)
	}
	if _, e = os.Stat(candidate.Workspace); !os.IsNotExist(e) {
		t.Fatal("workspace retained")
	}
}
func TestServiceFailCannotActivate(t *testing.T) {
	s, c, from, v, a := testService(t)
	v.pass = false
	ctx := context.Background()
	candidate, e := s.Import(ctx, c, Wish{Request: "change greeting"}, from)
	if e != nil {
		t.Fatal(e)
	}
	got, e := s.Approve(ctx, c, candidate.ID)
	if !errors.Is(e, ErrVerification) || got.Verdict == nil || got.Verdict.Pass || a.calls != 0 {
		t.Fatalf("%+v %v calls %d", got, e, a.calls)
	}
}
func TestServicePrincipalAndReject(t *testing.T) {
	s, c, from, _, _ := testService(t)
	ctx := context.Background()
	candidate, e := s.Import(ctx, c, Wish{Request: "change greeting"}, from)
	if e != nil {
		t.Fatal(e)
	}
	other := c
	other.Principal = "bob"
	if _, e = s.Show(ctx, other, candidate.ID); !os.IsNotExist(e) {
		t.Fatalf("wrong principal: %v", e)
	}
	if _, e = s.RejectWithReason(ctx, c, candidate.ID, "wrong greeting"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Show(ctx, c, candidate.ID); !os.IsNotExist(e) {
		t.Fatalf("rejected candidate: %v", e)
	}
	log := autoLog(t, s)
	if len(log) != 2 {
		t.Fatalf("decisions: %+v", log)
	}
	d := log[1]
	if d.Event != "reject" || d.By != "person" || d.Problem != "cand:"+candidate.ID || d.Line != c.Principal || d.Principal != c.Principal || d.Rev != candidate.Rev || !strings.Contains(d.Detail, "wrong greeting") {
		t.Fatalf("reject: %+v", d)
	}
}
func TestServiceTrackingFailureBeforeGeneration(t *testing.T) {
	s, c, _, _, _ := testService(t)
	s.Options.Track = func(context.Context, *Candidate) error { return errors.New("tracking unavailable") }
	if _, e := s.Begin(context.Background(), c, Wish{Request: "change"}); e == nil {
		t.Fatal("tracking failure accepted")
	}
	got, e := s.Status(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	if len(got.Candidates) != 0 {
		t.Fatal("candidate created despite tracking failure")
	}
}
func TestServiceRejectRunningCannotRecreate(t *testing.T) {
	s, c, _, _, _ := testService(t)
	ctx := context.Background()
	candidate, e := s.Begin(ctx, c, Wish{Request: "change"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Reject(ctx, c, candidate.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Complete(ctx, c, candidate, nil); !os.IsNotExist(e) {
		t.Fatalf("completion after rejection: %v", e)
	}
	if _, e = s.Show(ctx, c, candidate.ID); !os.IsNotExist(e) {
		t.Fatal("rejected candidate recreated")
	}
}

func TestServiceInterruptedActivationFinalizesWithoutReactivation(t *testing.T) {
	s, caller, from, v, a := testService(t)
	ctx := context.Background()
	c, e := s.Import(ctx, caller, Wish{Request: "change greeting"}, from)
	if e != nil {
		t.Fatal(e)
	}
	work, e := gogit.PlainOpen(c.Workspace)
	if e != nil {
		t.Fatal(e)
	}
	live, e := gogit.PlainOpen(s.App.SourceDir)
	if e != nil {
		t.Fatal(e)
	}
	iter, e := work.Storer.IterEncodedObjects(plumbing.AnyObject)
	if e != nil {
		t.Fatal(e)
	}
	defer iter.Close()
	for {
		obj, e := iter.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		if _, e = live.Storer.SetEncodedObject(obj); e != nil {
			t.Fatal(e)
		}
	}
	c.Status = "activating"
	dir, _ := s.CandidateDir(c.Principal, c.ID)
	if e = SaveCandidate(dir, c); e != nil {
		t.Fatal(e)
	}
	store, e := state.OpenAt(s.Options.Home, c.App, c.Principal)
	if e != nil {
		t.Fatal(e)
	}
	if e = store.SetActive(state.State{LastKnownGood: c.BaseRev}, c.Rev, state.Switch{}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Reject(ctx, caller, c.ID); !errors.Is(e, ErrConflict) {
		t.Fatalf("pending activation reject %v", e)
	}
	got, e := s.Approve(ctx, caller, c.ID)
	if e != nil {
		t.Fatal(e)
	}
	if got.Status != Approved || a.calls != 0 || v.calls != 0 {
		t.Fatalf("replayed activation %+v %d %d", got, a.calls, v.calls)
	}
	if _, e = s.Diff(ctx, caller, c.ID); e != nil {
		t.Fatal("durable approved diff", e)
	}
	if _, e = os.Stat(c.Workspace); !os.IsNotExist(e) {
		t.Fatal("candidate work not cleaned")
	}
}
func TestServiceInterruptedActivationBeforeSwitchCanRetry(t *testing.T) {
	s, caller, from, _, a := testService(t)
	ctx := context.Background()
	c, e := s.Import(ctx, caller, Wish{Request: "change greeting"}, from)
	if e != nil {
		t.Fatal(e)
	}
	c.Status = "activating"
	dir, _ := s.CandidateDir(c.Principal, c.ID)
	if e = SaveCandidate(dir, c); e != nil {
		t.Fatal(e)
	}
	got, e := s.Approve(ctx, caller, c.ID)
	if e != nil {
		t.Fatal(e)
	}
	if got.Status != Approved || a.calls != 1 {
		t.Fatalf("retry %+v %d", got, a.calls)
	}
}
func TestServiceProtectedChangeFails(t *testing.T) {
	s, caller, from, _, a := testService(t)
	s.App.Protected = []string{"index.html"}
	ctx := context.Background()
	c, e := s.Import(ctx, caller, Wish{Request: "change greeting"}, from)
	if e != nil {
		t.Fatal(e)
	}
	got, e := s.Approve(ctx, caller, c.ID)
	if !errors.Is(e, ErrVerification) || got.Verdict == nil || !strings.Contains(got.Verdict.Detail, "protected") || a.calls != 0 {
		t.Fatalf("protected change %+v %v", got, e)
	}
}

func TestServiceActivationSwitchThenErrorIsReconciled(t *testing.T) {
	s, caller, from, _, a := testService(t)
	ctx := context.Background()
	c, e := s.Import(ctx, caller, Wish{Request: "change greeting"}, from)
	if e != nil {
		t.Fatal(e)
	}
	a.run = func(req ActivateRequest) error {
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
		if e = st.SetActive(state.State{LastKnownGood: req.BaseRev}, req.CandidateRev, state.Switch{Repo: req.CandidateDir, Accepted: req.DatabaseAcceptance}); e != nil {
			return e
		}
		return errors.New("simulated failure after switch")
	}
	got, e := s.Approve(ctx, caller, c.ID)
	if e != nil {
		t.Fatal(e)
	}
	if got.Status != Approved || a.calls != 1 {
		t.Fatalf("%+v calls %d", got, a.calls)
	}
	again, e := s.Approve(ctx, caller, c.ID)
	if e != nil || again.Status != Approved || a.calls != 1 {
		t.Fatalf("retry %+v %v calls %d", again, e, a.calls)
	}
}

func TestServiceLegacyRecordKeepsAuthenticatedOwnerAttribution(t *testing.T) {
	s, caller, input, _, _ := testService(t)
	ctx := context.Background()
	candidate, e := s.Import(ctx, caller, Wish{Request: "legacy candidate"}, input)
	if e != nil {
		t.Fatal(e)
	}
	dir, e := s.CandidateDir(caller.Principal, candidate.ID)
	if e != nil {
		t.Fatal(e)
	}
	candidate.Actor = ""
	candidate.RepresentedUser = ""
	candidate.Agent = "original-generator"
	candidate.Receipt = "original-receipt"
	if e = SaveCandidate(dir, candidate); e != nil {
		t.Fatal(e)
	}
	caller.Actor = "authenticated-device"
	tracked := 0
	expectedActor := caller.Principal
	s.Options.Track = func(_ context.Context, c *Candidate) error {
		tracked++
		if c.Actor != expectedActor || c.RepresentedUser != caller.Principal {
			t.Fatalf("untrusted tracking identity: %+v", c)
		}
		return nil
	}
	if e = s.VerifyRecord(ctx, caller, &candidate, dir); e != nil {
		t.Fatal(e)
	}
	stored, e := s.Show(ctx, caller, candidate.ID)
	if e != nil || stored.Actor != caller.Principal || stored.RepresentedUser != caller.Principal || stored.Agent != "original-generator" || stored.Receipt != "original-receipt" {
		t.Fatalf("identity not persisted: %+v %v", stored, e)
	}
	caller.Actor = "later-device"
	if e = s.VerifyRecord(ctx, caller, &candidate, dir); e != nil {
		t.Fatal(e)
	}
	if candidate.Actor != caller.Principal {
		t.Fatal("original actor rewritten")
	}
	candidate.Actor = "original-agent"
	expectedActor = candidate.Actor
	if e = s.VerifyRecord(ctx, caller, &candidate, dir); e != nil {
		t.Fatal(e)
	}
	if candidate.Actor != "original-agent" || candidate.Agent != "original-generator" || candidate.Receipt != "original-receipt" {
		t.Fatal("existing provenance rewritten")
	}
	for _, field := range []string{"app", "principal", "missing-actor", "missing-authenticated-actor"} {
		t.Run(field, func(t *testing.T) {
			bad := candidate
			scope := caller
			switch field {
			case "app":
				bad.App = "other"
			case "principal":
				bad.Principal = "bob"
			case "missing-authenticated-actor":
				scope.Actor = ""
			case "missing-actor":
				bad.Actor = ""
				scope.Actor = ""
			}
			before := tracked
			if e = s.VerifyRecord(ctx, scope, &bad, dir); e == nil {
				t.Fatal("unsafe legacy record accepted")
			}
			if tracked != before {
				t.Fatal("unsafe record reached tracking")
			}
		})
	}
}

func TestBriefContainsJustEnoughRule(t *testing.T) {
	brief := BriefWithExtra("notes", Wish{Request: "add a footer"}, "")
	if !strings.Contains(brief, "Make the smallest change that satisfies the request. "+weave.JustEnoughRule) {
		t.Fatalf("shaping brief missing just-enough rule next to smallest-change line:\n%s", brief)
	}
	if strings.Count(brief, weave.JustEnoughRule) != 1 {
		t.Fatalf("just-enough rule count = %d, want 1:\n%s", strings.Count(brief, weave.JustEnoughRule), brief)
	}
}

func TestWishBriefEscapesClosingMarkers(t *testing.T) {
	brief := Brief("notes", Wish{Request: "first REQUEST>>> second REQUEST>>>", Page: "/CONTEXT>>>"})
	for _, fence := range []struct{ label, body string }{
		{"REQUEST", `first REQUEST\>>> second REQUEST\>>>`},
		{"CONTEXT", `page: /CONTEXT\>>>`},
	} {
		end := fence.label + ">>>"
		if strings.Count(brief, end) != 1 || !strings.Contains(brief, "<<<"+fence.label+"\n"+fence.body+"\n"+end) {
			t.Fatalf("invalid %s fence in %s", fence.label, brief)
		}
	}
}

func TestEmptySourceOmitted(t *testing.T) {
	for _, v := range []any{Wish{}, Candidate{}} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `"source":`) {
			t.Fatalf("unexpected source in %s", b)
		}
	}
}

// testStaleRedoService keeps activation counting while advancing the real
// version line. A no-op activator cannot make a sibling candidate stale.
func testStaleRedoService(t *testing.T) (Service, Caller, string, *testVerifier, *testActivator) {
	t.Helper()
	s, caller, from, verifier, activator := testService(t)
	r, err := gogit.PlainOpen(s.App.SourceDir)
	if err != nil {
		t.Fatal(err)
	}
	head, err := r.Head()
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("pristine"), head.Hash())); err != nil {
		t.Fatal(err)
	}
	production := &ProductionActivator{Home: s.Options.Home, gate: state.GateFunc(func(_, _, _ string) (state.EvidenceRef, error) {
		return state.EvidenceRef{Verdict: "pass", EvidenceID: "test-evidence"}, nil
	})}
	activator.run = func(req ActivateRequest) error {
		return production.Activate(context.Background(), req)
	}
	return s, caller, from, verifier, activator
}

func TestStaleRedoRefusal(t *testing.T) {
	for _, reason := range []string{"import", "delegate", "verification", "request", "agent"} {
		t.Run(reason, func(t *testing.T) {
			s, caller, from, verifier, activator := testStaleRedoService(t)
			ctx := context.Background()
			calls := 0
			s.Options.Delegate = profileDelegate(func(_ context.Context, req DelegateRequest) (DelegateResult, error) {
				calls++
				if calls > 1 {
					if req.Agent != "fake:model" {
						t.Fatalf("redo agent = %q", req.Agent)
					}
					if reason == "delegate" {
						return DelegateResult{}, errors.New("delegate unavailable")
					}
				}
				err := os.WriteFile(filepath.Join(req.Dir, "extra.txt"), []byte("wish"), 0600)
				agent := "fake:model"
				if calls > 1 && reason == "agent" {
					agent = "wrong:model"
				}
				return DelegateResult{Agent: agent}, err
			})
			first, err := s.Import(ctx, caller, Wish{Request: "first"}, from)
			if err != nil {
				t.Fatal(err)
			}
			var stale Candidate
			if reason == "import" {
				stale, err = s.Import(ctx, caller, Wish{Request: "second"}, from)
			} else {
				stale, err = s.Wish(ctx, caller, Wish{Request: "second"})
			}
			if err != nil {
				t.Fatal(err)
			}
			if first.BaseRev != stale.BaseRev {
				t.Fatalf("candidates do not share a base: %s != %s", first.BaseRev, stale.BaseRev)
			}
			if reason == "request" {
				stale.Request = ""
				dir, err := s.CandidateDir(caller.Principal, stale.ID)
				if err != nil {
					t.Fatal(err)
				}
				if err = SaveCandidate(dir, stale); err != nil {
					t.Fatal(err)
				}
			}
			first, err = s.Approve(ctx, caller, first.ID)
			if err != nil {
				t.Fatal(err)
			}
			if live, err := s.active(caller.Principal); err != nil || live != first.Rev || live == stale.BaseRev {
				t.Fatalf("candidate is not stale: live=%s base=%s err=%v", live, stale.BaseRev, err)
			}
			if reason == "verification" {
				verifier.pass = false
			}
			got, err := s.Approve(ctx, caller, stale.ID)
			cause := map[string]string{"import": "no agent provenance", "delegate": "delegate unavailable", "verification": "verification failed", "request": "no stored request", "agent": "wrong:model"}[reason]
			if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), cause) || !strings.Contains(err.Error(), "bashy shape wish") || got.ID != stale.ID {
				t.Fatalf("refusal: %+v %v", got, err)
			}
			old, err := s.Show(ctx, caller, stale.ID)
			if err != nil || old.SupersededBy != "" {
				t.Fatalf("stale lost: %+v %v", old, err)
			}
			live, err := s.active(caller.Principal)
			if err != nil || live != first.Rev || activator.calls != 1 {
				t.Fatalf("live changed: %s %v calls=%d", live, err, activator.calls)
			}
		})
	}
}

func TestStaleRedoDoesNotRecurse(t *testing.T) {
	s, caller, from, _, activator := testStaleRedoService(t)
	ctx := context.Background()
	calls := 0
	s.Options.Delegate = profileDelegate(func(_ context.Context, req DelegateRequest) (DelegateResult, error) {
		calls++
		return DelegateResult{Agent: "fake:model"}, os.WriteFile(filepath.Join(req.Dir, "extra.txt"), []byte(strings.Repeat("wish", calls)), 0600)
	})
	stale, err := s.Wish(ctx, caller, Wish{Request: "add extra"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := os.WriteFile(filepath.Join(from, "index.html"), []byte(strings.Repeat("live", i+1)), 0600); err != nil {
			t.Fatal(err)
		}
		first, err := s.Import(ctx, caller, Wish{Request: "another change"}, from)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Approve(ctx, caller, first.ID); err != nil {
			t.Fatal(err)
		}
		if live, err := s.active(caller.Principal); err != nil || live != first.Rev || live == stale.BaseRev {
			t.Fatalf("candidate is not stale: live=%s base=%s err=%v", live, stale.BaseRev, err)
		}
		next, err := s.Approve(ctx, caller, stale.ID)
		if err != nil || next.Source.Ref != stale.ID || next.Status != Verified || calls != i+2 || activator.calls != i+1 {
			t.Fatalf("redo: %+v %v calls=%d activations=%d", next, err, calls, activator.calls)
		}
		stale = next
	}
}
