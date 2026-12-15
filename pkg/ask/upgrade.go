package ask

import (
	"context"
	_ "embed"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/team"
)

// Need kinds the release seat decides (Sprint 865).
const (
	NeedUpgrade = "upgrade"
	NeedInstall = "install"
	NeedBuild   = "build"
)

// ReleaseSeat is the host-scope seat the shipped `release` team template
// creates (`bashy team apply release --scope host`).
const ReleaseSeat = "release:host"

// LabelChecksumVerified is the evidence label of an upgrade whose download
// matches the vendor's published checksum.
const LabelChecksumVerified = "checksum-verified"

//go:embed default-rules.yaml
var defaultRulesYAML []byte

// defaultRules returns the owner rules shipped with bashy.
func defaultRules() (*RulesFile, error) {
	return ParseRules(defaultRulesYAML, "default-rules.yaml (shipped)")
}

// policyVerdict evaluates a need against the host rules file and,
// when no host rule matches it, the shipped defaults. A matching host rule
// with allow: owner turns asking back on.
func policyVerdict(req Request) (ruleVerdict, error) {
	return policyWithFallback(req, false)
}

func policyWithFallback(req Request, eligibleFix bool) (ruleVerdict, error) {
	host, _, err := LoadRules("")
	if err != nil {
		return ruleVerdict{}, err
	}
	if host != nil {
		matched := false
		for _, r := range host.Rules {
			if !host.matches(r, req) {
				continue
			}
			if r.Allow == RuleOwner {
				return ruleVerdict{cause: fmt.Sprintf("host rule %q says allow: owner", r.ID)}, nil
			}
			matched = true
		}
		if matched {
			return host.evaluate(req), nil
		}
	}
	if eligibleFix {
		return ruleVerdict{allowed: true}, nil
	}
	shipped, err := defaultRules()
	if err != nil {
		return ruleVerdict{}, err
	}
	return shipped.evaluate(req), nil
}

// RequestUpgrade raises a need of kind upgrade for moving tool from one
// version to another and returns nil only when the chain approved it. digest
// is the sha256 the caller already verified against the vendor's published
// checksums; undo is the command that restores the previous version.
//
// With the shipped rule the release seat approves at once and the person is
// told what changed and how to undo it. Otherwise the request waits for the
// chain's answer until ctx ends.
func RequestUpgrade(ctx context.Context, tool, from, to, digest, undo string) error {
	return requestUpgrade(ctx, tool, from, to, digest, undo, nil)
}

func requestUpgrade(ctx context.Context, tool, from, to, digest, undo string, risk []string) error {
	return handleUpgrade(ctx, tool, from, to, digest, undo, risk, nil)
}

// PollUpgrade lets scheduled work leave a question with the release seat
// and consume its answer on a later tick. Persist id with the run, never
// share it across upgrades.
func PollUpgrade(ctx context.Context, tool, from, to, digest, undo string, id *string) error {
	if id == nil {
		return fmt.Errorf("approve: supply an upgrade request id destination")
	}
	return handleUpgrade(ctx, tool, from, to, digest, undo, nil, id)
}

func handleUpgrade(ctx context.Context, tool, from, to, digest, undo string, risk []string, id *string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tool, to, undo = strings.TrimSpace(tool), strings.TrimSpace(to), strings.TrimSpace(undo)
	if tool == "" || to == "" || undo == "" {
		return fmt.Errorf("approve: an upgrade request needs the tool, the new version and the undo command — pass all three to ask.RequestUpgrade")
	}
	sum := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(digest), "sha256:"))
	if b, err := hex.DecodeString(sum); err != nil || len(b) != 32 {
		return fmt.Errorf("approve: upgrade of %s to %s has no verified sha256 digest (got %q) — verify the download against the vendor's published checksums first (bashy tool upgrade %s --check)", tool, to, digest, tool)
	}
	title := fmt.Sprintf("Upgrade %s from %s to %s (sha256 %s)", tool, firstNonEmpty(strings.TrimSpace(from), "none"), to, sum)
	spec := NeedSpec{
		Kind: NeedUpgrade, Title: title, Risk: risk,
		Labels: []string{LabelChecksumVerified},
		Refs:   []string{"undo: " + undo},
		Key:    NeedUpgrade + "\x00" + tool + "\x00" + from + "\x00" + to + "\x00" + sum + "\x00" + strings.Join(normTags(risk), "\x00"),
		At:     "steward",
	}
	if _, ok := team.RoleScope(ReleaseSeat); ok {
		spec.At = ReleaseSeat
	}
	var r Request
	var err error
	if id != nil && *id != "" {
		r, err = Load(*id)
		if err != nil {
			return err
		}
		if !r.IsNeed() || r.Approval.Need.Key != spec.Key {
			return fmt.Errorf("approve: release changed; inspect bashy approve show %s", *id)
		}
	} else {
		r, err = RaiseNeed(spec)
		if err != nil {
			return err
		}
		if id != nil {
			*id = r.ID
		}
	}
	d, ok := LoadDecision(r.ID)
	if !ok {
		if err := decideUpgradeByRule(r.ID, title, undo); err != nil {
			return err
		}
		if id != nil {
			d, ok = LoadDecision(r.ID)
			if !ok {
				return fmt.Errorf("approve: upgrade pending; inspect bashy approve show %s", r.ID)
			}
		} else {
			d, err = WaitDecision(ctx, r.ID)
			if err != nil {
				return fmt.Errorf("approve: upgrade of %s to %s is not approved yet: %w — see who holds it with bashy approve show %s, keep the command running while awaiting approval", tool, to, err, r.ID)
			}
		}
	}
	if !d.Allowed() {
		return fmt.Errorf("approve: upgrade of %s to %s was denied by %s (%s) — %s stays at %s; see bashy approve show %s", tool, to, d.By, firstNonEmpty(d.Reason, "no reason given"), tool, firstNonEmpty(from, "its current version"), r.ID)
	}
	return nil
}

// decideUpgradeByRule settles a pending upgrade need held by the release seat
// when an owner rule grants it, and tells the person. A need the rules do not
// grant moves to the person; one held elsewhere is left for its holder.
func decideUpgradeByRule(id, title, undo string) error {
	lock, err := lockApprovalRoutes()
	if err != nil {
		return err
	}
	release := func() {
		if lock != nil {
			_ = lock.Release()
			lock = nil
		}
	}
	defer release()
	r, err := Load(id)
	if err != nil {
		return err
	}
	if _, decided := LoadDecision(id); decided {
		return nil
	}
	n := r.Approval.Need
	if n.RequestRoute == nil || n.CurrentLink != ReleaseSeat || nonDelegable(n.Risk) {
		return nil
	}
	verdict, err := policyVerdict(r)
	if err != nil || !verdict.allowed {
		if escErr := escalateToOwner(r); escErr != nil {
			return escErr
		}
		return err
	}
	holder, human := n.Holder, n.Human
	if _, err := settleApproval(r, Decision{
		Verdict: VerdictAllow, By: holder, OnBehalfOf: human, Via: ViaAgent, RuleID: verdict.ruleID,
		Reason: "release seat, rule " + verdict.ruleID,
	}, DecideOpts{}, release); err != nil {
		return err
	}
	body := fmt.Sprintf("%s. Approved by %s (%s) under rule %s. Undo: %s. To be asked first, add a rule with match: {kind: upgrade} and allow: owner to approve-rules.yaml in the bashy home.",
		title, holder, ReleaseSeat, verdict.ruleID, undo)
	if err := bus.Publish(bus.Notification{Principal: "bashy", To: human, Body: body}); err != nil {
		return fmt.Errorf("approve: the upgrade was approved but telling %s failed: %w — show it with bashy approve show %s", human, err, id)
	}
	return nil
}
