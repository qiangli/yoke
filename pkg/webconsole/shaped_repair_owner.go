// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/qiangli/yoke/pkg/ask"
	shapecore "github.com/qiangli/yoke/pkg/shape"
	"github.com/qiangli/yoke/pkg/shape/selfbin"
)

// Repairs of apps that carry a behaviour contract (Sprint 824 S12). A starter
// and every app made from one ships spec/CONTRACT.md. Such an app's repair
// candidate must also pass that contract and shape-lint before anything
// else happens to it; then, unless the owner set the app's autonomy to auto,
// it is not activated: it waits as a request for review and the owner gets
// one decision ("apply this fix?") on their chain of command, whose answer
// approves it through the normal approval path. Apps without a contract keep
// the existing repair behaviour.

const repairContract = "spec/CONTRACT.md"

// repairGate runs the app's contract and lint on the candidate workspace.
// It returns "" when they pass, or the reason. ok is false for an app that
// carries no contract.
var repairGate = func(ctx context.Context, work string) (reason string, ok bool) {
	if _, err := os.Stat(filepath.Join(work, repairContract)); err != nil {
		return "", false
	}
	bashy := selfbin.Resolve("")
	if out, err := runGate(ctx, work, bashy, "shape-lint", work); err != nil {
		return "shape-lint: " + lastLine(out), true
	}
	if out, err := runGate(ctx, work, bashy, "conform", "run", filepath.Join(work, repairContract), "--dir", work, "--timeout", "180s"); err != nil {
		return "contract: " + firstFailure(out), true
	}
	return "", true
}

func runGate(ctx context.Context, dir, bashy string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, bashy, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "BASHY_HINTS=off", "GOWORK=off")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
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

// repairNeedsOwner reports whether a contract-bearing app's passing repair
// must wait for the owner: true unless the owner set the autonomy level to
// auto for the candidate's user or the app.
func (a *shapedApp) repairNeedsOwner(c Candidate) bool {
	level, err := a.candidateService().Level(coreCandidate(c))
	return err != nil || level != shapecore.LevelAuto
}

// repairWaitingReason marks a repair that passed every check, the contract
// included, and waits for the owner's decision.
const repairWaitingReason = "passed the app's contract; waiting for the owner's decision"

// raiseRepairDecision asks the owner, through their chain of command, whether
// to apply a waiting repair, and approves it on "apply".
func (a *shapedApp) raiseRepairDecision(principal string, in Incident, c Candidate) {
	if c.ID == "" {
		return
	}
	key := "app:" + a.name + "/repair-" + c.ID
	title := fmt.Sprintf("%s: a fix for the %s error at %s passed the app's contract. Apply it?", a.name, in.Kind, in.Path)
	r, err := ask.RaiseNeed(ask.NeedSpec{Kind: "decision", Title: title, Key: key, App: a.name, Recommend: "apply",
		Options: []ask.ApprovalOption{{ID: "apply", Name: "Apply the fix"}, {ID: "keep", Name: "Keep it for review"}},
		Refs:    []string{key, "incident:" + in.ID}})
	if err != nil {
		slog.Warn("shaped repair: cannot ask the owner", "app", a.name, "candidate", c.ID, "err", err,
			"fix", "bashy shape approve "+a.name+" "+c.ID)
		return
	}
	go func() {
		d, err := ask.WaitDecision(context.Background(), r.ID)
		if err != nil || d.Verdict != ask.VerdictAllow || (d.OptionID != "" && d.OptionID != "apply") {
			return // kept for review: the candidate stays a request the owner can approve later
		}
		if _, err := a.candidateService().Approve(context.Background(), a.caller(a.ownerPrincipal()), c.ID); err != nil {
			slog.Warn("shaped repair: the owner's approval did not activate the fix", "app", a.name, "candidate", c.ID, "err", err,
				"fix", "bashy shape approve "+a.name+" "+c.ID)
		}
	}()
}
