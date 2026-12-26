// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package shape

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/qiangli/yoke/pkg/shape/evidence"
	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/shape/verify"
)

var ErrGeniePending = errors.New("shape: previous genie change pending; wait for its first use or check bashy shape auto log")

const genieView = "cmd/server/view.json"

// Genie runs a local transformation on the same isolated checkout used by
// imported wishes. Neither the signal nor the candidate goes to a delegate.
func (s Service) Genie(ctx context.Context, caller Caller, w Wish, apply func(string) error) (Candidate, error) {
	w.Source.Kind = "genie"
	s.Options.Track = nil
	c, err := s.importChanges(ctx, caller, w, "", apply)
	if err != nil {
		return c, err
	}
	out, err := s.autoDecide(ctx, c, false)
	return out.Candidate, err
}

// GenieSummaries changes the display of existing data, preserving other values.
func GenieSummaries(dir string, show bool) error {
	p := filepath.Join(dir, genieView)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	b, err := root.ReadFile(genieView)
	if err != nil {
		return err
	}
	var view map[string]json.RawMessage
	if err = json.Unmarshal(b, &view); err != nil || view == nil {
		return fmt.Errorf("shape: invalid view at %s; check bashy shape history", p)
	}
	view["show_summaries"], _ = json.Marshal(show)
	b, err = json.MarshalIndent(view, "", "  ")
	if err != nil {
		return err
	}
	return root.WriteFile(genieView, append(b, '\n'), 0600)
}

func (s Service) genieReady(principal string) error {
	home, err := s.home()
	if err != nil {
		return err
	}
	if !state.AutoEnabled(home) {
		return ErrAutoOff
	}
	if state.GeniePending(home, s.App.Name, principal) {
		return ErrGeniePending
	}
	return nil
}

// decideGenie deliberately bypasses waiting, owner notifications and stale
// candidate regeneration. approve holds both locks across checks and switch.
func (s Service) decideGenie(ctx context.Context, c Candidate) (AutoOutcome, error) {
	out := AutoOutcome{Level: LevelAuto, Candidate: c, Action: "none"}
	if c.Status != Ready && c.Status != Verified {
		return out, nil
	}
	s.Options.Track = nil
	caller := Caller{Principal: c.Principal, Actor: "genie", RepresentedUser: c.RepresentedUser}
	got, err := s.approve(ctx, caller, c.ID)
	if err == nil {
		out.Action, out.Candidate = "activated", got
		s.LogDecision(got, "activation", "activated", got.Rev)
		return out, nil
	}
	if errors.Is(err, ErrGeniePending) {
		out.Action = "waiting"
		return out, nil
	}
	if got.Status == Approved || got.Status == "activating" {
		out.Candidate = got
		return out, err
	}
	out.Action = "dropped"
	out.Candidate.Status = Rejected
	out.Candidate.Error = err.Error()
	s.LogDecision(c, "autonomy", "dropped", err.Error())
	// Re-read under the candidate lock. Never discard an uncertain switch.
	l, e := s.lock(caller)
	if e != nil {
		return out, e
	}
	defer l.Release()
	cur, d, e := s.loadForDecision(caller, c.ID)
	if e != nil {
		return out, e
	}
	if cur.Status != Ready && cur.Status != Verified {
		return out, ErrConflict
	}
	return out, os.RemoveAll(d)
}

// Check the committed delta before the verifier can run anything. The first
// generator only toggles one presentation preference. Restricting the entire
// delta also protects checks, schemas, permissions and CLI/MCP operation parity.
func genieDelta(work string, c Candidate) error {
	if err := TouchesProtected(work, c.BaseRev, c.Rev, []string{"checks", "spec", "contract.bsh", "shape.yaml", "shaped.json"}); err != nil {
		return err
	}
	repo, err := gogit.PlainOpen(work)
	if err != nil {
		return err
	}
	base, err := repo.CommitObject(plumbing.NewHash(c.BaseRev))
	if err != nil {
		return err
	}
	rev, err := repo.CommitObject(plumbing.NewHash(c.Rev))
	if err != nil {
		return err
	}
	a, err := base.Tree()
	if err != nil {
		return err
	}
	b, err := rev.Tree()
	if err != nil {
		return err
	}
	changes, err := a.Diff(b)
	if err != nil {
		return err
	}
	if len(changes) != 1 || changes[0].From.Name != genieView || changes[0].To.Name != genieView || changes[0].From.TreeEntry.Mode != filemode.Regular || changes[0].To.TreeEntry.Mode != filemode.Regular {
		return errors.New("genie can only change an existing summary view; use bashy shape wish for other changes")
	}
	before, after, err := changes[0].Files()
	if err != nil {
		return err
	}
	old, err := before.Contents()
	if err != nil {
		return err
	}
	fresh, err := after.Contents()
	if err != nil {
		return err
	}
	var prev, next map[string]any
	if json.Unmarshal([]byte(old), &prev) != nil || json.Unmarshal([]byte(fresh), &next) != nil || prev == nil || next == nil {
		return errors.New("invalid view; inspect bashy shape history")
	}
	show, ok := next["show_summaries"].(bool)
	if !ok || prev["show_summaries"] == show {
		return errors.New("no new summary setting; inspect bashy shape history")
	}
	prev["show_summaries"] = show
	if !reflect.DeepEqual(prev, next) {
		return errors.New("other view changes cannot be undone safely; use bashy shape wish")
	}
	return nil
}

func (s Service) genieChecks(ctx context.Context, c Candidate, d string) error {
	if err := s.genieReady(s.candidateActivationPrincipal(c)); err != nil {
		return err
	}
	work := filepath.Join(d, "work")
	if err := genieDelta(work, c); err != nil {
		return err
	}
	// Lint and effect discovery see exactly the commit being activated.
	// Imported ignored files and a dirty workspace cannot supply a passing check.
	var isolated string
	err := withVerifyHead(work, c.Rev, func() error {
		var e error
		isolated, e = verify.IsolatedClone(work, c.Rev)
		return e
	})
	if err != nil {
		return err
	}
	defer os.RemoveAll(isolated)
	var effects []string
	if s.Options.Effects != nil {
		effects, err = s.Options.Effects(ctx, isolated, c.Rev)
	} else {
		var contract verify.Contract
		contract, err = verify.UnitReader{}.ReadContract(isolated)
		effects = contract.Effects
	}
	if err != nil {
		return err
	}
	if err := genieEffects(s.App.Name, isolated, effects, s.Options.GenieTemplates); err != nil {
		return err
	}
	var runner verify.Runner
	if v, ok := s.Verifier().(interface{ VerifyRunner() verify.Runner }); ok {
		runner = v.VerifyRunner()
	}
	if err := GenieGate(ctx, isolated, runner, s.Options.GenieTemplates); err != nil {
		return err
	}
	// The initial release may not have been activated via the verifier.
	// Verify it now so even the first undo can switch immediately.
	if _, production := s.Options.Activator.(*ProductionActivator); production {
		home, err := s.home()
		if err != nil {
			return err
		}
		line := s.candidateActivationPrincipal(c)
		if _, err = evidence.Require(home, evidence.Binding{Candidate: c.BaseRev, Principal: line, Verifier: verify.BuildID()}); err != nil {
			v, err := s.Verifier().Verify(ctx, VerifyRequest{App: c.App, Principal: line, SourceDir: s.App.SourceDir, CandidateDir: work, BaseRev: c.BaseRev, CandidateRev: c.BaseRev})
			if err != nil {
				return err
			}
			if !v.Pass {
				return fmt.Errorf("rollback verification failed; check bashy shape history %s: %s", c.App, v.Detail)
			}
		}
	}
	return nil
}

// GenieGate runs the starter bar in the trusted check environment. The
// caller has already frozen the checks and limited the candidate delta.
func GenieGate(ctx context.Context, dir string, runner verify.Runner, templates fs.FS) error {
	if runner == nil {
		runner = verify.TrustedRunner{}
	}
	tmp, err := os.MkdirTemp(dir, ".genie-gate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if templates == nil {
		return errors.New("no trusted starter lint; update with bashy update")
	}
	lint, err := fs.ReadFile(templates, "bundled/shape-lint/shape-lint.bsh")
	if err != nil {
		lint, err = fs.ReadFile(templates, "examples/shape-lint/shape-lint.bsh")
	}
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(tmp, "shape-lint.bsh"), lint, 0600); err != nil {
		return err
	}
	body := fmt.Sprintf(`set -eu
gate="$PWD/%s"
export HOME="$gate" TMPDIR="$gate" BASHY_ADAPTER_INPROC=1
mkdir "$gate/bin"
ln -s "$BASH" "$gate/bin/bashy"
export PATH="$gate/bin:$PATH"
`, filepath.Base(tmp))
	if _, err = os.Stat(filepath.Join(dir, "spec", "CONTRACT.md")); err == nil {
		body += `"$BASH" --bashsharp "$gate/shape-lint.bsh" "$PWD" --json >"$gate/lint.json"
bashy jq -e '[.findings[] | select(.rule == "verbs")] | length == 0' "$gate/lint.json"
bashy conform run spec/CONTRACT.md --dir "$PWD" --fresh-home --timeout 180s
`
	} else if os.IsNotExist(err) {
		// Read-only views have no starter dependencies. Validate their JSON
		// in-process so an isolated checker never provisions a CLI adapter.
		raw, e := os.ReadFile(filepath.Join(dir, "shaped.json"))
		var manifest map[string]json.RawMessage
		if e != nil || json.Unmarshal(raw, &manifest) != nil || manifest == nil {
			return errors.New("invalid shaped.json; check bashy shape-lint --data-view")
		}
		if raw, e = os.ReadFile(filepath.Join(dir, genieView)); e == nil {
			var view struct {
				Summaries *bool `json:"show_summaries"`
			}
			if json.Unmarshal(raw, &view) != nil || view.Summaries == nil {
				return errors.New("missing summary setting; check bashy shape-lint --data-view")
			}
		} else if !os.IsNotExist(e) {
			return e
		}
		body += `"$BASH" --bashsharp "$gate/shape-lint.bsh" --data-view "$PWD"
`
	} else {
		return err
	}
	script := filepath.Join(tmp, "gate.bsh")
	if err = os.WriteFile(script, []byte(body), 0600); err != nil {
		return err
	}
	out, err := runner.RunCheck(ctx, verify.CheckRun{Name: "genie-starter", Dir: dir, Script: script, Cap: "read,write,exec", CallLog: filepath.Join(tmp, "calls.log"), Timeout: 5 * time.Minute})
	if err != nil {
		return err
	}
	if out.Status != evidence.StatusPass {
		return fmt.Errorf("starter gate %s; check bashy shape-lint and bashy conform run: %s", out.Status, OneLine(out.Detail))
	}
	return nil
}

// The Go check in the shipped Today view declares provisioning effects.
// Exempt only the unchanged frozen check on that exact module. Never infer
// that an effect is safe from an app name or an agent's description.
func genieEffects(app, work string, effects []string, templates fs.FS) error {
	needsBuild := false
	for _, atom := range effects {
		switch atom {
		case "pure", "read":
		case "write", "exec", "net":
			if app != "today" || templates == nil {
				return fmt.Errorf("outside effect %q; use bashy shape wish", atom)
			}
			needsBuild = true
		default:
			return fmt.Errorf("outside effect %q; use bashy shape wish", atom)
		}
	}
	if !needsBuild {
		return nil
	}
	required := map[string]string{"go.mod": "app.mod", "contract.bsh": "contract.bsh", "cmd/server/main.go": "cmd/server/main.go.embed", "cmd/server/index.html": "cmd/server/index.html", "checks/go.bsh": "checks/go.bsh"}
	refusal := errors.New("unrecognized Today build or checks; inspect bashy shape history today")
	err := filepath.WalkDir(work, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(work, p)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		if name == ".git" {
			return filepath.SkipDir
		}
		if e.IsDir() {
			return nil
		}
		if !e.Type().IsRegular() {
			return refusal
		}
		if name == "shaped.json" || name == "site.json" || name == genieView {
			return nil
		}
		file, ok := required[name]
		if !ok {
			return refusal
		}
		want, err := fs.ReadFile(templates, "bundled/today/"+file)
		if err != nil {
			want, err = fs.ReadFile(templates, "examples/today/"+file)
		}
		if err != nil {
			return err
		}
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, want) {
			return refusal
		}
		delete(required, name)
		return nil
	})
	if err != nil {
		return err
	}
	if len(required) != 0 {
		return refusal
	}
	return nil
}
