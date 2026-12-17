package shape

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/yoke/pkg/shape/evidence"
	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/shape/verify"
)

var genieTestTemplates = fstest.MapFS{"examples/shape-lint/shape-lint.bsh": &fstest.MapFile{Data: []byte("exit 0")}}

type genieRunner struct{ fail, script string }

func (r *genieRunner) RunCheck(_ context.Context, c verify.CheckRun) (verify.Outcome, error) {
	if c.Name == "genie-starter" {
		b, err := os.ReadFile(c.Script)
		if err != nil {
			return verify.Outcome{}, err
		}
		r.script = string(b)
	}
	if r.fail == "check" && c.Name != "genie-starter" || r.fail == "lint" && c.Name == "genie-starter" {
		return verify.Outcome{Status: evidence.StatusFail}, nil
	}
	return verify.Outcome{Status: evidence.StatusPass}, nil
}

func genieFixture(t *testing.T) (Service, Caller, *genieRunner) {
	t.Helper()
	s, home, _, delegate := newScopedOwnerFixture(t, "{}")
	if err := state.SetAuto(home, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if delegate.calls != 0 {
			t.Errorf("leaked %d local wishes", delegate.calls)
		}
	})
	s.Options.Notify = func(context.Context, Notice) error { t.Fatal("premature notice or approval"); return nil }
	s.Options.Track = func(context.Context, *Candidate) error { t.Fatal("private signal in project tracker"); return nil }
	runner := new(genieRunner)
	s.Options.GenieTemplates = genieTestTemplates
	s.Options.Verifier = ProductionVerifier{Home: home, Runner: runner}
	dir := s.App.SourceDir
	p := filepath.Join(dir, genieView)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"heading":"My view"}`), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = wt.Add(genieView); err != nil {
		t.Fatal(err)
	}
	hash, err := wt.Commit("initial view", &gogit.CommitOptions{Author: &object.Signature{Name: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("pristine"), hash)); err != nil {
		t.Fatal(err)
	}
	return s, Caller{Principal: s.Owner(), Tier: "owner"}, runner
}

func TestGenieDropsWithoutApproval(t *testing.T) {
	for _, rule := range []string{"destroy", "spend", "cred", "priv", "send", "remote", "unknown", "net", "checks/added.bsh", "shape.yaml", "spec/CONTRACT.md", "public/page.html", "lint", "check", "links"} {
		t.Run(rule, func(t *testing.T) {
			s, caller, r := genieFixture(t)
			prev, err := s.active(caller.Principal)
			if err != nil {
				t.Fatal(err)
			}
			want := "outside effect"
			switch {
			case rule == "check":
				r.fail = rule
				want = "verification failed"
			case rule == "lint":
				r.fail = rule
				want = "starter gate"
			case rule == "links":
				want = "other view changes"
			case strings.Contains(rule, "."):
				want = "protected paths"
				if rule == "public/page.html" {
					want = "summary view"
				}
			default:
				s.Options.Effects = func(context.Context, string, string) ([]string, error) { return []string{rule}, nil }
			}
			c, err := s.Genie(context.Background(), caller, Wish{Request: "new view", Source: Source{Ref: "idea"}}, func(dir string) error {
				if e := GenieSummaries(dir, false); e != nil {
					return e
				}
				if rule == "links" {
					return os.WriteFile(filepath.Join(dir, genieView), []byte(`{"show_summaries":false,"links":["outside"]}`), 0600)
				}
				if !strings.Contains(rule, ".") {
					return nil
				}
				p := filepath.Join(dir, rule)
				if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
					return e
				}
				return os.WriteFile(p, []byte("changed"), 0600)
			})
			if err != nil || c.Status != Rejected || !strings.Contains(c.Error, want) {
				t.Fatalf("status %s reason %q error %v", c.Status, c.Error, err)
			}
			log := autoLog(t, s)
			if len(log) == 0 || log[len(log)-1].Result != "dropped" || log[len(log)-1].Detail == "" {
				t.Fatalf("log %v", log)
			}
			if got, e := s.Status(context.Background(), caller); e != nil || got.Active != prev || len(got.Candidates) > 0 {
				t.Fatalf("status %+v err %v", got, e)
			}
		})
	}
}

func TestGenieDormantOnDefaultLevel(t *testing.T) {
	s, caller, r := genieFixture(t)
	wish := Wish{Request: "hide summaries", Source: Source{Kind: "genie", Ref: "compact"}}
	c, err := s.Wish(context.Background(), caller, wish)
	if err != nil || c.Status != Approved || !strings.Contains(r.script, " --data-view") {
		t.Fatalf("%+v %v %q", c, err, r.script)
	}
	st, _ := state.OpenAt(s.Options.Home, s.App.Name, caller.Principal)
	v, e := st.Read()
	if e != nil || v.ActiveRevision != c.Rev || v.LastKnownGood != c.BaseRev || v.Genie == nil || v.Genie.Idea != "compact" || len(v.Notices) != 1 || v.Notices[0].Message != wish.Request {
		t.Fatalf("%+v %v", v, e)
	}
	if _, err = s.Wish(context.Background(), caller, wish); !errors.Is(err, ErrGeniePending) {
		t.Fatalf("second wish %v", err)
	}
}

func TestGenieContractGate(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "spec"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "spec", "CONTRACT.md"), []byte("# contract"), 0600); err != nil {
		t.Fatal(err)
	}
	r := new(genieRunner)
	if err := GenieGate(context.Background(), dir, r, genieTestTemplates); err != nil || !strings.Contains(r.script, "bashy conform run spec/CONTRACT.md") || !strings.Contains(r.script, "shape-lint") || !strings.Contains(r.script, "verbs") {
		t.Fatalf("%s %v", r.script, err)
	}
}
func TestGenieOff(t *testing.T) {
	f := newAutoFixture(t, "")
	if err := state.SetAuto(f.s.Options.Home, false); err != nil {
		t.Fatal(err)
	}
	_, err := f.s.Import(context.Background(), f.caller, Wish{Request: "new view", Source: Source{Kind: "genie"}}, f.from)
	if !errors.Is(err, ErrAutoOff) {
		t.Fatal(err)
	}
}

func TestGenieTodayNameCannotAuthorizeBuildEffects(t *testing.T) {
	for _, atom := range []string{"exec", "write", "net", "send", "cred", "priv", "spend", "destroy"} {
		if err := genieEffects("today", t.TempDir(), []string{atom}, genieTestTemplates); err == nil {
			t.Fatalf("accepted %s on an unrecognized module", atom)
		}
	}
}
