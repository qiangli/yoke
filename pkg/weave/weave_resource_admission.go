package weave

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/llmbudget"
	"github.com/spf13/cobra"
)

// WeaveResourceDemand describes one impending wrapper launch. An external
// harness cannot promise a finite token/spend total; those estimates are unknown.
type WeaveResourceDemand struct {
	Run, Queue, Model, Agent, Workspace string
	// ModelID is the provider-side id the tool is handed, when the launch
	// resolved one; Model is the binding's registry name. The gate guards a
	// coord claim on either.
	ModelID     string
	MemoryBytes uint64
}

// WeaveResourceHooks keeps native host observation outside weave (resources
// already imports weave). CheckHost must use the existing shared cache.
type WeaveResourceHooks struct {
	LookupIdentity   func(context.Context, int) (string, error)
	CheckHost        func(context.Context, WeaveResourceDemand) error
	RequireHostCheck bool
	Budget           *llmbudget.Gate
}
type weaveResourceKey struct{}

func WithWeaveResources(cmd *cobra.Command, hooks WeaveResourceHooks) {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	cmd.SetContext(context.WithValue(ctx, weaveResourceKey{}, hooks))
}
func weaveResourceHooks(ctx context.Context) WeaveResourceHooks {
	hooks, _ := ctx.Value(weaveResourceKey{}).(WeaveResourceHooks)
	if os.Getenv("BASHY_HOST_ADMISSION_POLICY") != "" {
		hooks.RequireHostCheck = true
	}
	return hooks
}
func weaveRunLifecycleLockPath(dir string, id int64) string {
	return filepath.Join(dir, "run-"+strconv.FormatInt(id, 10)+".lifecycle.lock")
}

func weaveRunLifecycleLock(dir string, id int64) (*lockfile.Lock, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return lockfile.TryAcquire(weaveRunLifecycleLockPath(dir, id), lockfile.Holder{Intent: "weave run lifecycle"})
}

const (
	weaveReservationTTL = 2 * time.Minute
	weaveRenewInterval  = 30 * time.Second
	weaveRenewTimeout   = 5 * time.Second
	// A run is cancelled once no renew has succeeded for ttl-margin, so it is
	// stopped before the reservation can lapse under it.
	weaveRenewSafetyMargin = 30 * time.Second
)

// weaveRenewLoop keeps one reservation alive. Only a definite loss, or a
// renew drought long enough for the reservation to expire, cancels the run.
type weaveRenewLoop struct {
	renew func(context.Context) error
	now   func() time.Time
	ttl   time.Duration
	log   io.Writer
	run   string
}

func (l weaveRenewLoop) serve(ctx context.Context, tick <-chan time.Time, cancel func()) {
	lastOK := l.now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
		}
		rctx, rcancel := context.WithTimeout(ctx, weaveRenewTimeout)
		err := l.renew(rctx)
		rcancel()
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			lastOK = l.now()
			continue
		}
		since := l.now().Sub(lastOK)
		switch {
		case errors.Is(err, llmbudget.ErrReservationMissing), errors.Is(err, llmbudget.ErrOwnerNotLive):
			fmt.Fprintf(l.log, "weave: run %s: resource reservation lost, cancelling run: %v\n", l.run, err)
			cancel()
			return
		case since >= l.ttl-weaveRenewSafetyMargin:
			fmt.Fprintf(l.log, "weave: run %s: no successful reservation renew for %s (ttl %s), cancelling run: %v\n", l.run, since.Round(time.Second), l.ttl, err)
			cancel()
			return
		default:
			fmt.Fprintf(l.log, "weave: run %s: reservation renew failed (will retry, last ok %s ago): %v\n", l.run, since.Round(time.Second), err)
		}
	}
}

type weaveAdmission struct {
	ctx     context.Context
	cancel  context.CancelFunc
	gate    *llmbudget.Gate
	owner   *llmbudget.OwnerLease
	request llmbudget.Request
	startID string
	done    chan struct{}
}

func beginWeaveAdmission(ctx context.Context, hooks WeaveResourceHooks, demand WeaveResourceDemand) (*weaveAdmission, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if hooks.RequireHostCheck && hooks.CheckHost == nil {
		return nil, errors.New("resource admission queued: host pressure policy requires an available host observer")
	}
	if hooks.CheckHost != nil {
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := hooks.CheckHost(checkCtx, demand)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("resource admission queued: %w", err)
		}
	}
	startID := ""
	if hooks.LookupIdentity != nil {
		lookupCtx, cancel := context.WithTimeout(ctx, time.Second)
		id, err := hooks.LookupIdentity(lookupCtx, os.Getpid())
		cancel()
		if err != nil || id == "" {
			return nil, fmt.Errorf("resource admission queued: wrapper birth identity unavailable: %v", err)
		}
		startID = id
	}
	gate := hooks.Budget
	if gate == nil {
		gate = llmbudget.DefaultFromEnv()
	}
	owner, err := gate.NewOwner(ctx, "weave:"+demand.Run)
	if err != nil {
		return nil, err
	}
	host, err := os.Hostname()
	if err != nil {
		owner.Close()
		return nil, err
	}
	req := llmbudget.Request{ID: "weave-" + owner.ID(), Owner: owner.ID(), Run: demand.Run, Host: host, Model: demand.Model, ModelID: demand.ModelID, Agent: demand.Agent, HostSlots: 1, MemoryBytes: demand.MemoryBytes, TTL: weaveReservationTTL, UnknownMemory: demand.MemoryBytes == 0}
	if demand.Model != "" || demand.ModelID != "" {
		req.Concurrency = 1
		req.UnknownTokens = true
	} // Opaque harness totals are unknown; hard token budgets fail closed
	admission, err := gate.Reserve(ctx, req)
	if err != nil || admission.Reservation == nil || admission.Decision.Action != llmbudget.Allow {
		owner.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("resource admission %s: %s", admission.Decision.Action, admission.Decision.Reason)
	}
	workCtx, cancel := context.WithCancel(ctx)
	a := &weaveAdmission{ctx: workCtx, cancel: cancel, gate: gate, owner: owner, request: admission.Reservation.Request, startID: startID, done: make(chan struct{})}
	loop := weaveRenewLoop{
		renew: func(c context.Context) error { return gate.Renew(c, req.ID, req.Owner, weaveReservationTTL) },
		now:   time.Now,
		ttl:   weaveReservationTTL,
		log:   os.Stderr,
		run:   demand.Run,
	}
	ticker := time.NewTicker(weaveRenewInterval)
	go func() {
		defer close(a.done)
		defer ticker.Stop()
		loop.serve(workCtx, ticker.C, a.cancel)
	}()
	return a, nil
}

// finish never infers termination from TTL or owner death. Cancellation and
// uncertain child survival retain the reservation for verified reconciliation.
func (a *weaveAdmission) finish(terminated bool, launched bool) error {
	if a == nil {
		return nil
	}
	a.cancel()
	<-a.done
	defer a.owner.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !launched {
		return a.gate.Release(ctx, a.request.ID, a.request.Owner)
	}
	if !terminated {
		return nil
	}
	return a.gate.ReconcileTerminated(ctx, a.request.ID, llmbudget.TerminationProof{Owner: a.request.Owner, Run: a.request.Run, Host: a.request.Host, VerifiedAt: time.Now().UTC(), Evidence: "weave wrapper synchronously waited for its owned child"})
}
func weaveRecordAdmission(it *weaveItem, a *weaveAdmission) {
	it.ResourceTerminated = false
	it.ResourceVerifiedAt = time.Time{}
	it.ChildPID, it.ChildGroup, it.ChildStartID = 0, 0, ""
	it.ProvisionGroup, it.ToolLaunchRecorded = weaveOwnProvisionGroup(), false
	it.PauseRequestedBy = ""
	it.PauseReason = ""
	it.PausedSession = ""
	it.WrapperStartID = a.startID
	it.ResourceReservationID = a.request.ID
	it.ResourceReservationOwner = a.request.Owner
}

// weaveRecordToolLaunch durably marks that the native tool is about to start.
// It precedes Start, so a missing mark plus an absent provisioning group proves
// the tool never ran; a present mark always requires recorded child evidence.
func weaveRecordToolLaunch(dir string, run int64, a *weaveAdmission) error {
	return withWeaveQueueLock(dir, func(q *weaveQueue) error {
		it := findWeaveItem(q, run)
		if it == nil || it.ResourceReservationID != a.request.ID || it.State != "working" {
			return errors.New("run ownership changed before tool launch")
		}
		it.ToolLaunchRecorded = true
		return nil
	})
}
func weaveRecordOwnedChild(ctx context.Context, dir string, run int64, cmd *exec.Cmd, a *weaveAdmission) error {
	if cmd.Process == nil {
		return errors.New("child process did not start")
	}
	hooks := weaveResourceHooks(ctx)
	if hooks.LookupIdentity == nil {
		// Direct yoke callers without the native observer can still launch.
		// They cannot later reconcile an orphan from a missing birth record.
		return nil
	}
	group, err := weaveOwnedChildGroup(cmd.Process.Pid)
	if err != nil {
		// A very short child can exit before inspection. Its synchronous Wait
		// still governs normal settlement, but an orphan cannot be reconciled.
		return nil
	}
	if group == 0 {
		return nil
	} // Windows has no portable group lifetime proof.
	lookupCtx, cancel := context.WithTimeout(ctx, time.Second)
	start, err := hooks.LookupIdentity(lookupCtx, cmd.Process.Pid)
	cancel()
	if err != nil || start == "" {
		return nil
	}
	return withWeaveQueueLock(dir, func(q *weaveQueue) error {
		it := findWeaveItem(q, run)
		if it == nil || it.ResourceReservationID != a.request.ID || it.State != "working" {
			return errors.New("run ownership changed before child registration")
		}
		it.ChildPID, it.ChildStartID, it.ChildGroup = cmd.Process.Pid, start, group
		return nil
	})
}

// Reconciliation is supported only for a recorded isolated child group. A
// vanished wrapper, expired lease, or an empty process listing is no proof.
func weaveReconcileOwnedTree(ctx context.Context, dir string, run int64) error {
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return err
	}
	it := findWeaveItem(q, run)
	if it == nil {
		return fmt.Errorf("run #%d not found", run)
	}
	if it.ResourceReservationID == "" || it.ResourceTerminated {
		return nil
	}
	if weaveWrapperMayBeActive(ctx, it) {
		return errors.New("wrapper may still be active; retry after it exits")
	}
	if it.ChildPID == 0 && !it.ToolLaunchRecorded && it.ProvisionGroup > 0 {
		return weaveSettlePreToolLaunch(ctx, dir, run, it)
	}
	if err := weaveRecordedGroupStopped(it); err != nil {
		return fmt.Errorf("run #%d reservation retained: %w", run, err)
	}
	verifiedAt := it.ResourceVerifiedAt
	if verifiedAt.IsZero() {
		verifiedAt = time.Now().UTC()
		if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
			cur := findWeaveItem(q, run)
			if cur == nil || cur.ResourceReservationID != it.ResourceReservationID || cur.ChildPID != it.ChildPID || cur.ChildStartID != it.ChildStartID || cur.ChildGroup != it.ChildGroup {
				return errors.New("run identity changed during reconciliation")
			}
			if cur.ResourceVerifiedAt.IsZero() {
				cur.ResourceVerifiedAt = verifiedAt
			} else {
				verifiedAt = cur.ResourceVerifiedAt
			}
			return nil
		}); err != nil {
			return err
		}
	}
	gate := weaveResourceHooks(ctx).Budget
	if gate == nil {
		gate = llmbudget.DefaultFromEnv()
	}
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	proof := llmbudget.TerminationProof{Owner: it.ResourceReservationOwner, Run: filepath.Join(dir, strconv.FormatInt(run, 10)), Host: host, VerifiedAt: verifiedAt, Evidence: fmt.Sprintf("recorded child pid %d birth %s isolated group %d absent", it.ChildPID, it.ChildStartID, it.ChildGroup)}
	if err := gate.ReconcileTerminated(ctx, it.ResourceReservationID, proof); err != nil {
		return fmt.Errorf("run #%d reservation retained: %w", run, err)
	}
	return withWeaveQueueLock(dir, func(q *weaveQueue) error {
		cur := findWeaveItem(q, run)
		if cur == nil || cur.ResourceReservationID != it.ResourceReservationID || cur.ChildPID != it.ChildPID || cur.ChildStartID != it.ChildStartID || cur.ChildGroup != it.ChildGroup {
			return errors.New("run identity changed during reconciliation; inspect queue before retry")
		}
		cur.ResourceTerminated = true
		return nil
	})
}

// weaveSettlePreToolLaunch releases a reservation whose wrapper died while
// provisioning. The proof is the recorded provisioning group being absent
// (wrapper and every clone/hydration subprocess gone) and no tool-launch mark.
// Nothing ran against the model, so the reservation is released, not charged.
func weaveSettlePreToolLaunch(ctx context.Context, dir string, run int64, it *weaveItem) error {
	if err := weaveProvisionGroupStopped(it.ProvisionGroup); err != nil {
		return fmt.Errorf("run #%d reservation retained: %w", run, err)
	}
	same := func(cur *weaveItem) bool {
		return cur != nil && cur.ResourceReservationID == it.ResourceReservationID && cur.ProvisionGroup == it.ProvisionGroup &&
			cur.ChildPID == 0 && !cur.ToolLaunchRecorded
	}
	if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		cur := findWeaveItem(q, run)
		if !same(cur) {
			return errors.New("run identity changed during reconciliation")
		}
		if cur.ResourceVerifiedAt.IsZero() {
			cur.ResourceVerifiedAt = time.Now().UTC()
		}
		return nil
	}); err != nil {
		return err
	}
	gate := weaveResourceHooks(ctx).Budget
	if gate == nil {
		gate = llmbudget.DefaultFromEnv()
	}
	if err := gate.Release(ctx, it.ResourceReservationID, it.ResourceReservationOwner); err != nil {
		return fmt.Errorf("run #%d reservation retained: %w", run, err)
	}
	return withWeaveQueueLock(dir, func(q *weaveQueue) error {
		cur := findWeaveItem(q, run)
		if !same(cur) {
			return errors.New("run identity changed during reconciliation; inspect queue before retry")
		}
		cur.ResourceTerminated = true
		weaveAppendComment(cur, "conductor", "system", fmt.Sprintf(
			"reservation released: provisioning group %d absent and the native tool launch was never recorded", it.ProvisionGroup))
		return nil
	})
}

// weaveWrapperMayBeActive is conservative: a live PID counts unless its birth
// identity is known to differ from the recorded wrapper (a reused PID).
func weaveWrapperMayBeActive(ctx context.Context, it *weaveItem) bool {
	if it.WrapperPid <= 0 || !pidAlive(it.WrapperPid) {
		return false
	}
	lookup := weaveResourceHooks(ctx).LookupIdentity
	if it.WrapperStartID == "" || lookup == nil {
		return true
	}
	lookupCtx, cancel := context.WithTimeout(ctx, time.Second)
	id, err := lookup(lookupCtx, it.WrapperPid)
	cancel()
	return err != nil || id == "" || id == it.WrapperStartID
}

var errWeaveWrapperReused = errors.New("wrapper PID was reused; refusing control")

func weaveVerifiedWrapper(ctx context.Context, it *weaveItem) error {
	if it.WrapperPid <= 0 || it.WrapperStartID == "" {
		return errors.New("wrapper identity unknown; cannot control legacy or unverified work")
	}
	hooks := weaveResourceHooks(ctx)
	if hooks.LookupIdentity == nil {
		return errors.New("native wrapper identity lookup unavailable")
	}
	id, err := hooks.LookupIdentity(ctx, it.WrapperPid)
	if err != nil {
		return err
	}
	if id != it.WrapperStartID {
		return errWeaveWrapperReused
	}
	return nil
}

func weaveControlOwned(dir string, q *weaveQueue, it *weaveItem) bool {
	actor, known := weaveConductorIdentity("")
	return known && actor != "" && weaveOwnerFor(dir, q, it) == actor
}

func weaveWaitOwnedChildTerminated(cmd *exec.Cmd) bool {
	deadline := time.Now().Add(time.Second)
	for {
		if weaveOwnedChildTerminated(cmd) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}
