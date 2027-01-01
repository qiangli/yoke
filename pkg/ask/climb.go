package ask

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/team"
)

// ClimbPending checks the approval queue at an existing activity boundary.
// The lock fences both concurrent sweeps and decisions. Re-read candidates
// under it so an earlier scan never advances a stale route.
func ClimbPending(now time.Time) error {
	requests, err := list(now)
	if err != nil {
		return fmt.Errorf("approve: read the approval store: %w — check BASHY_ASK_DIR and retry bashy approve list", err)
	}
	result := team.CheckManagers(now, needHuman())
	for _, r := range requests {
		if dueForClimb(r, now) {
			if _, decided := LoadDecision(r.ID); decided {
				continue
			}
			result = errors.Join(result, climbPendingRequest(r.ID, now))
		}
	}
	return result
}

// ForwardNeed moves one pending typed request to its next eligible chain link
// without changing the request itself. It is the explicit counterpart to the
// deadline-driven ClimbPending path for a holder that declines to decide.
func ForwardNeed(id string) error {
	lock, err := lockApprovalRoutes()
	if err != nil {
		return err
	}
	defer lock.Release()
	r, err := Load(id)
	if err != nil {
		return err
	}
	if !r.IsNeed() || !r.Pending(time.Now()) {
		return fmt.Errorf("approve: %s is not a pending typed needs request — inspect it with bashy approve show %s", id, id)
	}
	if _, decided := LoadDecision(id); decided {
		return nil
	}
	n := r.Approval.Need
	// A report is silent and never climbs to the owner (todo 8b2f9be8755f).
	if r.ClearableReport() || n.RequestRoute == nil || n.CurrentLink == "owner" {
		return nil
	}
	now := time.Now()
	// ClimbRequest follows the recorded chain and applies the next link's
	// current scope and liveness. Setting this request's deadline to now makes
	// this one holder-declined move immediate without sweeping other requests.
	n.NextClimb = now
	moved, err := team.ClimbRequest(n.RequestRoute, n.requestScope(r.Approval.Sprint, now), r.Created, now)
	if err != nil || !moved {
		return err
	}
	if n.CurrentLink == "owner" {
		n.Holder = n.Human
		n.OwnerNoticePending = true
	}
	n.syncLegacyRoute()
	return deliverClimbedRequest(r)
}

func dueForClimb(r Request, now time.Time) bool {
	if !r.IsNeed() || !r.Pending(now) {
		return false
	}
	// A report is silent: it never climbs the chain to the owner. It is
	// triaged from the feedback list and reaps itself after ReportTTL (todo
	// 8b2f9be8755f).
	if r.ClearableReport() {
		return false
	}
	n := r.Approval.Need
	return n.RequestRoute != nil &&
		((n.CurrentLink == "owner" && n.OwnerNoticePending) ||
			(n.CurrentLink != "owner" && !now.Before(n.NextClimb)) ||
			// Recheck availability under the same lock as a timeout. A live
			// holder keeps the original deadline and no file is rewritten.
			n.CurrentLink == "steward" || n.CurrentLink == "assistant" || strings.HasPrefix(n.CurrentLink, "conductor:"))
}

func climbPendingRequest(id string, now time.Time) error {
	lock, err := lockApprovalRoutes()
	if err != nil {
		return err
	}
	defer lock.Release()
	r, err := Load(id)
	if err != nil {
		if _, statErr := os.Stat(filepath.Join(requestDir(id), requestFile)); errors.Is(statErr, os.ErrNotExist) {
			return nil // cancelled or reaped after the scan
		}
		return err
	}
	if !dueForClimb(r, now) {
		return nil
	}
	if _, decided := LoadDecision(id); decided {
		return nil
	}
	n := r.Approval.Need
	if n.CurrentLink != "owner" {
		moved, err := team.ClimbRequest(n.RequestRoute, n.requestScope(r.Approval.Sprint, now), r.Created, now)
		if err != nil || !moved {
			return err
		}
		if n.CurrentLink == "owner" {
			n.Holder = n.Human
			n.OwnerNoticePending = true
		}
		n.syncLegacyRoute()
	}
	return deliverClimbedRequest(r)
}

// deliverClimbedRequest resolves the owner handoff before publishing the
// updated route, so a precedent or rejected question never enters their queue.
func deliverClimbedRequest(r Request) error {
	n := r.Approval.Need
	if n.OwnerNoticePending {
		d, err := prepareOwner(r)
		if err != nil {
			return err
		}
		if d.Precedent != "" {
			_, err := settleApproval(r, d, DecideOpts{}, nil)
			return err
		}
		if err := checkQuestion(r); err != nil {
			// Close the queued request and let its requester retrieve the
			// reason and resubmission command via show or wait --json.
			_, settleErr := settleApproval(r, Decision{
				By: "bashy", Via: viaQuestionRefused, Verdict: VerdictDeny, Reason: err.Error(),
			}, DecideOpts{}, nil)
			return settleErr
		}
	}
	if err := replaceRequest(r); err != nil {
		return err
	}
	if n.RequestRoute == nil {
		return nil
	}
	return notifyChainHolder(r)
}

func lockApprovalRoutes() (*lockfile.Lock, error) {
	if err := ensureDir(Dir()); err != nil {
		return nil, err
	}
	lock, err := lockfile.Acquire(filepath.Join(Dir(), "approvals.lock"), lockfile.Holder{Intent: "update approval route"})
	if err != nil {
		return nil, fmt.Errorf("approve: lock the approval store: %w — check BASHY_ASK_DIR and retry bashy approve list", err)
	}
	return lock, nil
}

func replaceRequest(r Request) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("approve: save route for %s: %w — retry bashy approve show %s after checking the approval store", r.ID, err, r.ID)
		}
	}()
	dir := requestDir(r.ID)
	tmp, err := os.CreateTemp(dir, ".request-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	encoder := json.NewEncoder(tmp)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(r); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, requestFile))
}

func notifyChainHolder(r Request) error {
	// A report needs no decision: it is never announced to anyone — not the
	// owner, not the steward, not a delegate. It is found in the feedback list
	// and triaged there (todo 8b2f9be8755f).
	if r.ClearableReport() {
		return nil
	}
	n := r.Approval.Need
	subject := "Approval waiting: bashy approve show " + r.ID
	if n.CurrentLink != "owner" {
		// The approval is already in the queue for seats without a bus reader.
		_ = notifyFn(firstNonEmpty(n.From, n.Human), n.Holder, subject)
		return nil
	}
	if !n.OwnerNoticePending {
		return nil
	}
	// The hosted feed reads this same pending approval. The local notify
	// event uses its recorded person, which may have no roster or cursor yet.
	if err := bus.Publish(bus.Notification{Principal: "bashy", To: n.Human, Body: subject}); err != nil {
		return fmt.Errorf("approve: notify the owner of %s: %w — open it with bashy approve show %s", r.ID, err, r.ID)
	}
	n.OwnerNoticePending = false
	return replaceRequest(r)
}
