// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	shapecore "github.com/qiangli/yoke/pkg/shape"
	"github.com/qiangli/yoke/pkg/shape/evidence"
	"github.com/qiangli/yoke/pkg/shape/verify"
)

// Repairs of apps that carry a behaviour contract (Sprint 824 S12). A starter
// and every app made from one ships spec/CONTRACT.md. Such an app's repair
// candidate must also pass the BASE revision's contract and shape-lint, run
// through the sealed verifier's own runner (the same containment, a scrubbed
// environment), before anything else happens to it. A candidate that changes
// spec/ is never judged by its own contract: it waits for the owner. Then,
// unless the owner set the app's autonomy to auto, the candidate is not
// activated: it waits as a request for review and the owner gets one decision
// ("apply this fix?") on their chain of command, whose answer approves it
// through the normal approval path. Apps without a contract keep the existing
// repair behaviour.

const (
	repairContract = "spec/CONTRACT.md"
	repairSpecDir  = "spec"
	// repairGateDir holds the base contract inside the candidate clone, the
	// only writable place for a contained check.
	repairGateDir = ".repair-gate"
	// repairDecisionWait bounds how long a waiter follows one decision; a
	// later incident of the same kind re-attaches one.
	repairDecisionWait = 7 * 24 * time.Hour
)

// repairGateResult is what the contract gate found.
type repairGateResult struct {
	contract bool   // the app carries a contract
	fail     string // the contract or lint failed: a failed attempt
	hold     string // the gate could not judge it: wait for the owner
}

// repairGate runs the base revision's contract and lint on the candidate.
var repairGate = func(ctx context.Context, runner verify.Runner, baseDir, work string) repairGateResult {
	base, err := os.ReadFile(filepath.Join(baseDir, repairContract))
	if err != nil {
		return repairGateResult{}
	}
	if changed, err := specChanged(baseDir, work); err != nil || changed {
		return repairGateResult{contract: true, hold: "the repair changes the app's spec; a contract change needs the owner's review"}
	}
	if runner == nil {
		return repairGateResult{contract: true, hold: "no contained runner to judge the contract"}
	}
	gate := filepath.Join(work, repairGateDir)
	if err := os.MkdirAll(gate, 0o700); err != nil {
		return repairGateResult{contract: true, hold: err.Error()}
	}
	defer os.RemoveAll(gate)
	if err := os.WriteFile(filepath.Join(gate, "CONTRACT.md"), base, 0o600); err != nil {
		return repairGateResult{contract: true, hold: err.Error()}
	}
	script := filepath.Join(gate, "gate.sh")
	body := "set -e\nbashy shape-lint \"$PWD\"\nbashy conform run " + repairGateDir + "/CONTRACT.md --dir \"$PWD\" --timeout 180s\n"
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		return repairGateResult{contract: true, hold: err.Error()}
	}
	out, err := runner.RunCheck(ctx, verify.CheckRun{Name: "repair-contract", Dir: work, Script: script,
		Cap: "read,write,exec,net", CallLog: filepath.Join(gate, "calls.log"), Timeout: 10 * time.Minute})
	switch {
	case err != nil || out.Status == evidence.StatusSkip:
		return repairGateResult{contract: true, hold: "could not run the app's contract: " + lastLine(fmt.Sprint(err, " ", out.Detail))}
	case out.Status == evidence.StatusPass:
		return repairGateResult{contract: true}
	default:
		return repairGateResult{contract: true, fail: "contract: " + firstFailure(out.Detail)}
	}
}

// specChanged reports whether the candidate's spec/ differs from the base's.
func specChanged(baseDir, work string) (bool, error) {
	read := func(root string) (map[string][]byte, error) {
		files := map[string][]byte{}
		dir := filepath.Join(root, repairSpecDir)
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				return nil
			}
			b, err := os.ReadFile(p)
			rel, _ := filepath.Rel(dir, p)
			files[rel] = b
			return err
		})
		return files, err
	}
	before, err := read(baseDir)
	if err != nil {
		return true, err
	}
	after, err := read(work)
	if err != nil {
		return true, err
	}
	if len(before) != len(after) {
		return true, nil
	}
	for name, b := range before {
		if a, ok := after[name]; !ok || !bytes.Equal(a, b) {
			return true, nil
		}
	}
	return false, nil
}

// firstFailure is the first non-passing line of a conform run.
func firstFailure(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "PASS") {
			return line
		}
	}
	return lastLine(out)
}

func (a *shapedApp) repairRunner() verify.Runner {
	if v, ok := a.opts.Verifier.(interface{ VerifyRunner() verify.Runner }); ok {
		return v.VerifyRunner()
	}
	return nil
}

// repairNeedsOwner reports whether a contract-bearing app's passing repair
// must wait for the owner: true unless the owner set the autonomy level to
// auto for the candidate's user or the app.
func (a *shapedApp) repairNeedsOwner(c Candidate) bool {
	level, err := a.candidateService().Level(coreCandidate(c))
	return err != nil || level != shapecore.LevelAuto
}

// repairWaitingReason marks a repair kept for the owner's decision.
const repairWaitingReason = "waiting for the owner's decision"

func isRepairWaiting(reason string) bool { return strings.HasSuffix(reason, repairWaitingReason) }

// repairWaiters keeps one waiter per pending decision and the latest
// candidate it should approve.
var repairWaiters sync.Map // key -> *repairWaiter

type repairWaiter struct {
	mu        sync.Mutex
	candidate string
	incident  string
	principal string
}

// raiseRepairDecision asks the owner, through their chain of command, whether
// to apply a waiting repair. One decision per app and failing path: a
// recurrence while it waits updates the candidate it would approve.
func (a *shapedApp) raiseRepairDecision(principal string, in Incident, c Candidate, why string) {
	if c.ID == "" {
		return
	}
	key := "app:" + a.name + "/repair:" + in.Kind.String() + ":" + in.Path
	title := fmt.Sprintf("%s: a fix for the %s error at %s is ready (%s). Apply it?", a.name, in.Kind, in.Path, strings.TrimSuffix(why, "; "+repairWaitingReason))
	options := []ask.ApprovalOption{{ID: "apply", Name: "Apply the fix"}, {ID: "keep", Name: "Keep it for review"}}
	recommend := "apply"
	if line, blocked := a.candidateService().BuildApproval(coreCandidate(c)); blocked != "" {
		title, options, recommend = title+" "+blocked, options[1:], "keep"
	} else if line != "" {
		title += " " + line
	}
	r, err := ask.RaiseNeed(ask.NeedSpec{Kind: "decision", Title: title, Key: key, App: a.name, Recommend: recommend,
		Options: options,
		Refs:    []string{key, "incident:" + in.ID, "candidate:" + c.ID}})
	if err != nil {
		slog.Warn("shaped repair: cannot ask the owner", "app", a.name, "candidate", c.ID, "err", err,
			"fix", "bashy shape approve "+a.name+" "+c.ID)
		return
	}
	w := &repairWaiter{candidate: c.ID, incident: in.ID, principal: principal}
	if prev, loaded := repairWaiters.LoadOrStore(key, w); loaded {
		p := prev.(*repairWaiter)
		p.mu.Lock()
		p.candidate, p.incident, p.principal = c.ID, in.ID, principal
		p.mu.Unlock()
		return
	}
	go func() {
		defer repairWaiters.Delete(key)
		ctx, cancel := context.WithTimeout(context.Background(), repairDecisionWait)
		defer cancel()
		d, err := ask.WaitDecision(ctx, r.ID)
		if err != nil || d.Verdict != ask.VerdictAllow || (d.OptionID != "" && d.OptionID != "apply") {
			return // kept for review: the candidate stays a request the owner can approve later
		}
		w.mu.Lock()
		cand, incident, who := w.candidate, w.incident, w.principal
		w.mu.Unlock()
		if _, err := a.candidateService().Approve(context.Background(), a.caller(a.ownerPrincipal()), cand); err != nil {
			slog.Warn("shaped repair: the owner's approval did not activate the fix", "app", a.name, "candidate", cand, "err", err)
			_, _ = ask.RaiseNeed(ask.NeedSpec{Kind: "info", App: a.name, Key: key + ":not-applied",
				Title: fmt.Sprintf("%s: the fix you approved could not be applied (%v). Run bashy shape status %s to review it.", a.name, err, a.name)})
			return
		}
		if st, err := a.store(who); err == nil {
			if incidents, err := openIncidents(st); err == nil {
				_, _, _ = incidents.Heal(incident, time.Now().UTC())
			}
		}
	}()
}
