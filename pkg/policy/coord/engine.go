// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package coord

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/role"
)

const kindRepo = "repo"

var (
	// ErrFenced is returned when a Refresh, Release or Acquire presents an
	// epoch that is no longer the claim's: the claim was taken over (or
	// re-acquired) since the caller last held it, so the caller must stop
	// acting on it.
	ErrFenced = errors.New("coord: claim fenced — the presented epoch is stale, the claim was taken over since you held it")
	// ErrNotHeld is returned when a claim to refresh does not exist.
	ErrNotHeld = errors.New("coord: claim is not held")
	// ErrEpochMismatch is a Backend's compare-and-swap failure: the stored
	// record changed since the caller read it.
	ErrEpochMismatch = errors.New("coord: stored epoch changed under the commit")
)

// Request asks the ledger for a claim on one ref.
type Request struct {
	originalPath string
	pathDir      string
	Ref          Ref
	// Members are what the claim covers; empty resolves through the kind's
	// provider, then defaults to the ref's own name.
	Members []string
	Holder  principal.Ref
	Intent  string
	// Story optionally records the `[sprint/]story-id` this claim serves so
	// story closure and sprint end can reclaim it automatically.
	Story string
	// Mode is ModeLease, ModeAttached or ModeAnnounce; empty takes the kind's
	// first permitted mode.
	Mode  string
	Force bool
	// Wait retries a conflicted acquisition for up to this long.
	Wait time.Duration
	// Epoch, when set, must be the epoch of the claim as it stands now; a
	// different one — or no claim at all — means it moved on and the request
	// fails with ErrFenced.
	Epoch uint64
}

// Grant is a successful hold. Epoch is the fencing token: present it to
// Refresh and ReleaseRef, and hand it to whatever the claim protects.
type Grant struct {
	Claim *Claim
	Epoch uint64
}

// store is the engine over one registry directory.
type store struct{ dir string }

// AcquireRef takes or refreshes a claim on r.Ref. It is idempotent for the same
// holder (no epoch bump); a new acquisition — first, or after the previous
// holder lapsed, released or was forced out — bumps the key's epoch.
func AcquireRef(ctx context.Context, r Request) (Grant, error) {
	if r.Mode == ModeAttached {
		return Grant{}, fmt.Errorf("claim: attached holds carry a kernel lock; use AcquireAttachedRef")
	}
	return store{DefaultDir()}.acquireWait(ctx, acquireSpec{req: r}, r.Wait)
}

// Refresh heartbeats the caller's claim. epoch 0 means "my current claim".
func Refresh(ctx context.Context, ref Ref, holder principal.Ref, epoch uint64) (Grant, error) {
	if err := ctx.Err(); err != nil {
		return Grant{}, err
	}
	return store{DefaultDir()}.refresh(ref, holder, epoch)
}

// ReleaseRef drops the caller's claim. epoch 0 means "my current claim" and
// is accepted only when the holder matches; releasing an absent claim is a
// no-op.
func ReleaseRef(ctx context.Context, ref Ref, holder principal.Ref, epoch uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return store{DefaultDir()}.release(ref, holder, epoch)
}

// AcquireAttachedRef takes a kernel-backed hold on ref for one child process.
func AcquireAttachedRef(ctx context.Context, r Request) (Grant, *lockfile.Lock, error) {
	if err := ctx.Err(); err != nil {
		return Grant{}, nil, err
	}
	return store{DefaultDir()}.attachedWait(ctx, r)
}

type acquireSpec struct {
	automatic bool
	req       Request
	// legacy is the holder-keyed project claim: Roots, one file per holder.
	legacy bool
	roots  []string
	// attached means the caller already holds the kernel lock, so any other
	// attached record for the key is a leftover from a dead process.
	attached bool
	ticket   string
}

func (s store) acquireWait(ctx context.Context, sp acquireSpec, wait time.Duration) (Grant, error) {
	if sp.legacy {
		sp.req.Members = projectMembers(sp.roots)
	} else {
		sp.req = sp.req.Prepare()
	}
	deadline := time.Now().Add(wait)
	if wait > 0 && customBackend(mapBare(normRef(sp.req.Ref)).Kind) == nil {
		if sp.req.Force {
			return Grant{}, fmt.Errorf("claim: --force cannot join a queue")
		}
		id, leave, err := s.enqueue(sp, deadline)
		if err != nil {
			return Grant{}, err
		}
		sp.ticket = id
		defer leave()
	}
	backoff := 20 * time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return Grant{}, err
		}
		g, err := s.acquire(sp)
		if sp.ticket != "" && errors.Is(err, ErrQueueCanceled) && !time.Now().Before(deadline) {
			// Our own ticket lapsed at the deadline between the loop's check
			// and the locked turn: the wait ran out. Answer as a non-waiting
			// acquire would, so the caller sees the holder (a Conflict), not a
			// canceled ticket that it reports as a storage error.
			final := sp
			final.ticket = ""
			g, err = s.acquire(final)
		}
		var conflict *Conflict
		var queued *QueueBlocked
		if err == nil || wait <= 0 || (!errors.As(err, &conflict) && !errors.As(err, &queued)) || !time.Now().Before(deadline) {
			return g, err
		}
		d := min(backoff, time.Until(deadline))
		if d > 0 {
			select {
			case <-ctx.Done():
				return Grant{}, ctx.Err()
			case <-time.After(d):
			}
		}
		backoff = min(backoff*2, 2*time.Second)
	}
}

func (s store) backend(kind string) Backend {
	if b := customBackend(kind); b != nil {
		return b
	}
	return fileBackend{dir: s.dir}
}

// txn runs fn with the right serialization for the backend: the whole
// read-decide-write cycle under claims.lock for the file store, a bare
// compare-and-swap for a custom one.
func (s store) txn(b Backend, fn func(locked bool) error) error {
	if _, ok := b.(fileBackend); ok {
		return withDirLock(s.dir, func() error { return fn(true) })
	}
	return fn(false)
}

func commit(b Backend, locked bool, key string, prevRev uint64, next *Claim) error {
	if fb, ok := b.(fileBackend); ok && locked {
		return fb.commitLocked(key, prevRev, next)
	}
	return b.CommitIfRev(key, prevRev, next)
}

func (s store) acquire(sp acquireSpec) (Grant, error) {
	r := sp.req
	holder := r.Holder
	var ref Ref
	var key string
	if sp.legacy {
		ref = Ref{Kind: kindRepo}
		if len(sp.roots) > 0 {
			ref.Name = filepath.Base(sp.roots[0])
		}
		key = holderKey(holder)
	} else {
		ref = normRef(r.Ref)
		if ref.Name == "" {
			return Grant{}, fmt.Errorf("claim: resource name is required")
		}
		// A bare name a provider claims resolves to its full ref first, so
		// the key, the backend and the members all see the same claim.
		ref = mapBare(ref)
		key = ref.String()
	}
	// The kind a ref claims as may come from a provider (a registry entry
	// declaring its kind), not from the ref's own kind token. The claim
	// stays stored under the requested ref either way.
	kind := effectiveKind(ref)
	mode := r.Mode
	if sp.attached {
		mode = ModeAttached
	}
	if mode == "" && !sp.legacy {
		mode = ModeLease
		if len(kind.Modes) > 0 {
			mode = kind.Modes[0]
		}
	}
	if mode != "" && !kind.allows(mode) {
		return Grant{}, fmt.Errorf("claim: kind %q does not permit mode %q", kind.Name, mode)
	}
	if mode == ModeAttached && !sp.attached {
		return Grant{}, fmt.Errorf("claim: attached holds carry a kernel lock; use AcquireAttachedRef")
	}
	var members []string
	if sp.legacy {
		members = sp.req.Members
		if members == nil {
			members = sp.roots
		}
	} else {
		var err error
		if members, err = resolveMembers(kind, ref, r.Members); err != nil {
			return Grant{}, err
		}
	}

	b := s.backend(ref.Kind)
	if sp.legacy {
		b = fileBackend{dir: s.dir}
	}
	var grant Grant
	err := s.txn(b, func(locked bool) error {
		var last error
		for range 3 {
			g, err := s.acquireOnce(b, locked, sp, ref, key, kind, mode, members)
			if err == nil {
				grant = g
				return nil
			}
			last = err
			// Only an unforced request on an unlocked backend retries a lost
			// compare-and-swap. A forced acquisition never retries silently:
			// its audit record names exactly one attempt, and a fresh attempt
			// over a state the first one did not see is a new takeover the
			// caller must ask for.
			if locked || r.Force || !errors.Is(err, ErrEpochMismatch) {
				break
			}
		}
		return last
	})
	return grant, err
}

// forceStepHook is a test seam. When set, it runs at the named stage of a
// forced displacement: "audited" — the record is durable, nothing published
// yet; "published" — the replacement is live, the displaced cross-key claims
// not yet removed. nil in production.
var forceStepHook func(stage string)

func forceStep(stage string) {
	if forceStepHook != nil {
		forceStepHook(stage)
	}
}

// acquireOnce is one read-decide-write attempt. A forced grant that displaces
// anyone is only real once its audit record is durable, so the record is
// written FIRST and nothing changes if it cannot be; then the replacement is
// published; then the displaced claims are removed. There is no rollback.
func (s store) acquireOnce(b Backend, locked bool, sp acquireSpec, ref Ref, key string, kind Kind, mode string, members []string) (Grant, error) {
	r := sp.req
	var queued time.Time
	if locked {
		var err error
		queued, err = s.checkTicket(sp.ticket)
		if err != nil {
			return Grant{}, err
		}
	}
	now := time.Now().UTC()
	loaded, err := b.Load(key)
	if err != nil {
		return Grant{}, err
	}
	var prevRev, prevEpoch uint64
	prev := loaded
	if loaded != nil {
		prevRev, prevEpoch = loaded.Rev, loaded.Epoch
		// An attached record is diagnostic; the kernel lock is authoritative.
		if loaded.Mode == ModeAttached && (sp.attached || !s.attachedHeld(b, loaded)) {
			prev = nil
		}
	}
	// A presented token names the claim as it stands now; an absent claim, or
	// another holder's, never satisfies an old one.
	if r.Epoch != 0 && (loaded == nil || r.Epoch != prevEpoch) {
		return Grant{}, ErrFenced
	}

	var displaced []*Claim // everything this grant overrides, for the audit
	var crossKey []*Claim  // the part of it stored under other keys
	reuse := false
	if prev != nil {
		if sameHolder(prev.Holder, r.Holder) {
			if r.Epoch == 0 {
				if e, ok := b.(interface{ MissingEpoch(uint64) error }); ok {
					return Grant{}, e.MissingEpoch(prev.Epoch)
				}
			}
			// A genuinely live attached hold is never replaced; a detached lease
			// of the same holder may become attached under the kernel lock.
			if prev.Mode == ModeAttached {
				return Grant{}, &Conflict{Claim: prev}
			}
			reuse = !sp.legacy || Intersects(prev.Members, members)
		} else if !prev.Liveness(now).Takeable() {
			if prev.Mode == ModeAttached || !r.Force {
				return Grant{}, &Conflict{Claim: prev}
			}
			displaced = append(displaced, prev)
		}
	}

	// Cross-key matching needs the whole ledger, which only the file store
	// can enumerate.
	fb, isFile := b.(fileBackend)
	if isFile {
		all, err := listFiles(s.dir)
		if err != nil {
			return Grant{}, err
		}
		// The request as one side of the check — a set when the ref claims
		// under a kind other than its own (a resource under its declared
		// kind), exactly as Guard sees it.
		want := party{kind: kind, name: ref.Name, members: members, set: ref.Kind != kind.Name}
		for _, o := range all {
			if o.key() == key {
				continue
			}
			state := o.Liveness(now)
			if state == role.LivenessLapsed && len(o.ScriptRuns) > 0 && o.Resource == "" && o.Mode != ModeAttached {
				// Reuse the transaction's scan and preserve the fencing history.
				_ = fb.commitLocked(o.key(), o.Rev, nil)
			}
			if o.Mode == ModeAttached && r.matchesPath(o) {
				return Grant{}, &Conflict{Claim: o}
			}
			if sameHolder(o.Holder, r.Holder) || state.Takeable() {
				continue
			}
			if !kindsConflict(want, claimParty(o)) {
				continue
			}
			if o.Mode == ModeAttached || !r.Force {
				return Grant{}, &Conflict{Claim: o}
			}
			displaced = append(displaced, o)
			crossKey = append(crossKey, o)
		}
	}

	// Check the process after any wait for the ledger.
	var run *ScriptRun
	if sp.automatic {
		run = gitRun()
	}
	if reuse && (run != nil || len(prev.ScriptRuns) > 0) && prev.Stale(now) {
		reuse = false
	}
	if isFile && !reuse && !r.Force {
		want := party{kind: kind, name: ref.Name, members: members, set: ref.Kind != kind.Name}
		if err := s.queueTurn(sp.ticket, want, now); err != nil {
			return Grant{}, err
		}
	}
	c := &Claim{
		SchemaVersion: SchemaVersion,
		// The effective kind, so later claims meet this one under the
		// rule it was taken under. For every ref without a provider
		// override this is the ref's own kind, unchanged.
		Kind:       kind.Name,
		Members:    members,
		Mode:       mode,
		Holder:     r.Holder,
		Intent:     r.Intent,
		Story:      strings.TrimSpace(r.Story),
		AcquiredAt: now,
		Heartbeat:  now,
		PID:        os.Getpid(),
	}
	if sp.legacy {
		c.Roots = sp.roots
		c.Project = ref.Name
		if sp.automatic && run != nil && (!reuse || len(prev.ScriptRuns) > 0) {
			if reuse {
				c.ScriptRuns = surviving(prev.ScriptRuns)
			}
			if !slices.Contains(c.ScriptRuns, *run) {
				c.ScriptRuns = append(c.ScriptRuns, *run)
			}
		}
	} else {
		c.Resource = ref.Name
		if ref.Kind != kind.Name {
			c.Via = ref.Kind
		}
	}
	if reuse {
		c.RelativePaths = prev.RelativePaths
	}
	if r.pathDir != "" {
		if c.RelativePaths == nil {
			c.RelativePaths = make(map[string][]string)
		}
		dirs := c.RelativePaths[r.originalPath]
		if !slices.Contains(dirs, r.pathDir) {
			c.RelativePaths[r.originalPath] = append(dirs, r.pathDir)
		}
	}
	if !queued.IsZero() {
		c.QueueWait = max(0, now.Sub(queued))
	}
	if reuse {
		c.QueueWait = prev.QueueWait
		if r.originalPath != "" {
			for _, name := range prev.Members {
				if !slices.Contains(c.Members, name) {
					c.Members = append(c.Members, name)
				}
			}
		}
		// Preserve the original acquisition time across a refresh, so "since 3pm"
		// means when the work started, not when the last command ran.
		if !prev.AcquiredAt.IsZero() {
			c.AcquiredAt = prev.AcquiredAt
		}
		if c.Intent == "" {
			c.Intent = prev.Intent
		}
		if c.Story == "" {
			c.Story = prev.Story
		}
		// A v1 record has no epoch; its first v2 refresh makes it epoch 1.
		c.Epoch = max(prev.Epoch, 1)
	} else {
		c.Epoch = prevEpoch + 1
	}

	// Order of the forced path — audit, publish, remove — and why:
	//
	//   1. The audit record goes first, fsynced. An override nobody can see is
	//      an override nobody can audit, so if the record cannot be written
	//      the takeover does not happen: nothing has been changed yet.
	//   2. The replacement is published. A same-key displacement is this one
	//      commit. If it fails after a successful audit there is no
	//      compensation: a second record marks the takeover aborted (best
	//      effort) and the commit error is returned. The caller's retry loop
	//      never re-runs a forced attempt.
	//   3. The displaced cross-key claims are removed, still inside the
	//      transaction. A crash between 2 and 3 leaves both claims live, which
	//      still excludes every third party — Guard treats overlapping live
	//      claims as conflicting for everyone but their holders — and prune or
	//      the next forced acquisition heals it. Publishing first means no
	//      moment exists in which the resource is unclaimed.
	//
	// A backend with its own durable takeover journal records the transition
	// inside its commit, so step 1 is its own.
	_, selfAudited := b.(interface{ AuditsForce() })
	audited := len(displaced) > 0 && !selfAudited
	if audited {
		if err := auditForce(ref, r, displaced); err != nil {
			return Grant{}, fmt.Errorf("claim: forced acquisition of %s refused — the audit record could not be written, so nothing was changed: %w", ref, err)
		}
		forceStep("audited")
	}
	if err := commit(b, locked, key, prevRev, c); err != nil {
		if audited {
			auditForceAborted(ref, r, displaced, err)
			return Grant{}, fmt.Errorf("claim: forced acquisition of %s aborted — the takeover was audited but its commit failed, and a forced acquisition is never retried silently: %w", ref, err)
		}
		return Grant{}, err
	}
	if len(crossKey) > 0 {
		forceStep("published")
		for _, o := range crossKey {
			if err := fb.commitLocked(o.key(), o.Rev, nil); err != nil {
				return Grant{}, fmt.Errorf("claim: %s is held, but the displaced claim %s could not be removed (both stay live until the next forced acquisition or prune): %w", ref, o.key(), err)
			}
		}
	}
	if !isFile {
		stored, err := b.Load(key)
		if err != nil || stored == nil {
			return Grant{}, fmt.Errorf("claim: backend did not return committed claim: %v", err)
		}
		if !sameHolder(stored.Holder, c.Holder) {
			return Grant{}, ErrFenced
		}
		c = stored
	}
	return Grant{Claim: c, Epoch: c.Epoch}, nil
}

// attachedHeld reports whether an attached record's kernel lock is still
// held. A custom backend has no lock file to consult; its record stands.
func (s store) attachedHeld(b Backend, c *Claim) bool {
	if _, ok := b.(fileBackend); !ok {
		return true
	}
	_, held := lockfile.Owner(keyedLockPath(s.dir, c.Address()))
	return held
}

func (s store) acquireAttached(r Request) (Grant, *lockfile.Lock, error) {
	return s.attachedWait(context.Background(), r)
}
func (s store) acquireAttachedTicket(r Request, ticket string) (Grant, *lockfile.Lock, error) {
	ref := normRef(r.Ref)
	if ref.Name == "" {
		return Grant{}, nil, fmt.Errorf("claim: resource name is required")
	}
	ref = mapBare(ref)
	h := lockfile.Holder{Name: r.Holder.Name, PID: os.Getpid(), Intent: r.Intent, Since: time.Now()}
	lockPath := keyedLockPath(s.dir, ref)
	var l *lockfile.Lock
	var err error
	if r.Wait > 0 {
		l, err = lockfile.AcquireWithin(lockPath, r.Wait, h)
	} else {
		l, err = lockfile.TryAcquire(lockPath, h)
	}
	if err != nil {
		if c, _ := s.backend(ref.Kind).Load(ref.String()); c != nil && c.Resource == ref.Name {
			return Grant{}, nil, &Conflict{Claim: c}
		}
		if owner, ok := lockfile.HeldBy(err); ok {
			return Grant{}, nil, &Conflict{Claim: &Claim{
				SchemaVersion: SchemaVersion, Kind: ref.Kind, Resource: ref.Name, Mode: ModeAttached,
				Holder: principal.Ref{Name: owner.Name}, Intent: owner.Intent,
				AcquiredAt: owner.Since, Heartbeat: owner.Since, PID: owner.PID,
			}}
		}
		return Grant{}, nil, err
	}
	r.Ref = ref
	g, err := s.acquire(acquireSpec{req: r, attached: true, ticket: ticket})
	if err != nil {
		_ = l.Release()
		return Grant{}, nil, err
	}
	return g, l, nil
}

func (s store) refresh(ref Ref, holder principal.Ref, epoch uint64) (Grant, error) {
	claims, err := s.update(ref, holder, epoch, false)
	if err != nil {
		return Grant{}, err
	}
	return Grant{Claim: claims[0], Epoch: claims[0].Epoch}, nil
}

func (s store) release(ref Ref, holder principal.Ref, epoch uint64) error {
	_, err := s.update(ref, holder, epoch, true)
	return err
}

// update validates every fence and child hold before changing any key.
// Return the actual records so the CLI can report them after the lock drops.
func (s store) update(ref Ref, holder principal.Ref, epoch uint64, release bool) ([]*Claim, error) {
	req := (Request{Ref: ref, Holder: holder}).Prepare()
	b := s.backend(req.Ref.Kind)
	key := req.Ref.String()
	var claims []*Claim
	err := s.txn(b, func(locked bool) error {
		var err error
		claims, err = req.lookup(b)
		if err != nil {
			return err
		}
		if len(claims) == 0 {
			if release {
				return nil
			}
			if epoch != 0 {
				return fmt.Errorf("%w: %s no longer exists", ErrFenced, key)
			}
			return fmt.Errorf("%w: %s", ErrNotHeld, key)
		}
		for _, prev := range claims {
			if epoch == 0 {
				if e, ok := b.(interface{ MissingEpoch(uint64) error }); ok {
					return e.MissingEpoch(prev.Epoch)
				}
			}
			if err := checkHeld(prev, holder, epoch); err != nil {
				return err
			}
			if release && prev.Mode == ModeAttached {
				return fmt.Errorf("claim: %s is attached to a live child and cannot be released separately", prev.Resource)
			}
		}
		now := time.Now().UTC()
		for i, prev := range claims {
			if prev.Mode == ModeAttached {
				continue
			}
			if req.originalPath != "" {
				key = prev.key()
			}
			var next *Claim
			if !release {
				copy := *prev
				copy.Heartbeat = now
				next = &copy
				claims[i] = next
			}
			if err := commit(b, locked, key, prev.Rev, next); err != nil {
				return err
			}
		}
		return nil
	})
	return claims, err
}

// checkHeld decides whether holder, presenting epoch, may act on prev. An
// epoch other than the claim's is a fence no matter who holds it now; epoch 0
// is "my current claim", which only the holder may say.
func checkHeld(prev *Claim, holder principal.Ref, epoch uint64) error {
	if epoch != 0 && epoch != prev.Epoch {
		return ErrFenced
	}
	if !sameHolder(prev.Holder, holder) {
		return &Conflict{Claim: prev}
	}
	return nil
}

func normRef(ref Ref) Ref {
	ref.Kind, ref.Name = strings.TrimSpace(ref.Kind), strings.TrimSpace(ref.Name)
	if ref.Kind == "" {
		ref.Kind = KindName
	}
	return ref
}

func resolveMembers(kind Kind, ref Ref, given []string) ([]string, error) {
	if len(given) > 0 {
		return append([]string(nil), given...), nil
	}
	if p, ok := providerFor(ref.Kind); ok {
		return p.Members(ref.Name)
	}
	if kind.Match == MatchName {
		return nil, nil
	}
	return []string{ref.Name}, nil
}

// name is what the claim is called: the resource, or a project claim's label.
func (c *Claim) name() string {
	if c.Resource != "" {
		return c.Resource
	}
	return c.Project
}

// Ref is the claim's effective kind and name, used for matching.
func (c *Claim) Ref() Ref {
	c.normalize()
	return Ref{Kind: c.Kind, Name: c.name()}
}

// Address is the ref a caller types to reach this claim: the kind it was
// requested under, which differs from Ref's kind for a registry entry claimed
// under its declared kind.
func (c *Claim) Address() Ref {
	r := c.Ref()
	if c.Via != "" {
		r.Kind = c.Via
	}
	return r
}

// Key is the claim's ledger storage key: its address ref, or holder:<id> for a
// holder-keyed project claim.
func (c *Claim) Key() string { return c.key() }

// key is the claim's storage key: its ref, or its holder for a project claim.
func (c *Claim) key() string {
	if c.Resource != "" {
		return c.Address().String()
	}
	return holderKey(c.Holder)
}

// normalize reads a v1 record as v2: project claims are repo claims over their
// roots, resource claims are name claims.
func (c *Claim) normalize() {
	if c.Kind == "" {
		if c.Resource != "" {
			c.Kind = KindName
		} else {
			c.Kind = kindRepo
		}
	}
	if len(c.Members) == 0 && c.Resource == "" {
		c.Members = c.Roots
	}
}

func holderKey(h principal.Ref) string { return "holder:" + holderID(h) }

func holderID(h principal.Ref) string {
	id := h.Episode
	if id == "" {
		id = h.Name + "@" + h.Host
	}
	if id == "" || id == "@" {
		id = "unattributed"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '-'
	}, id)
}

// keyedClaimPath is one file per (kind, name). Kind name keeps the v1
// resource-<sha> layout so existing records and kernel locks stay addressable.
func keyedClaimPath(dir string, ref Ref) string {
	return filepath.Join(dir, keyedBase(ref)+".json")
}

func keyedLockPath(dir string, ref Ref) string {
	return filepath.Join(dir, keyedBase(ref)+".lock")
}

func keyedBase(ref Ref) string {
	if ref.Kind == KindName {
		return "resource-" + resourceKey(ref.Name)
	}
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, ref.Kind)
	sum := sha256.Sum256([]byte(ref.String()))
	return fmt.Sprintf("claim-%s-%x", safe, sum[:])
}

// fileBackend is the default Backend: one JSON file per key under dir, with a
// sidecar holding the high-water epoch so a deleted key never reuses one.
type fileBackend struct{ dir string }

func (f fileBackend) path(key string) string {
	if id, ok := strings.CutPrefix(key, "holder:"); ok {
		return filepath.Join(f.dir, id+".json")
	}
	kind, name, _ := strings.Cut(key, ":")
	return keyedClaimPath(f.dir, Ref{Kind: kind, Name: name})
}

func readClaimFile(path string) (*Claim, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var c Claim
	if json.Unmarshal(b, &c) != nil || c.SchemaVersion == "" {
		return nil, nil // a corrupt record is no claim
	}
	c.normalize()
	return &c, nil
}

func (f fileBackend) Load(key string) (*Claim, error) { return readClaimFile(f.path(key)) }

func (f fileBackend) CommitIfRev(key string, prevRev uint64, next *Claim) error {
	return withDirLock(f.dir, func() error { return f.commitLocked(key, prevRev, next) })
}

// commitLocked is CommitIfRev for a caller already holding claims.lock.
func (f fileBackend) commitLocked(key string, prevRev uint64, next *Claim) error {
	path := f.path(key)
	cur, err := readClaimFile(path)
	if err != nil {
		return err
	}
	var curRev uint64
	if cur != nil {
		curRev = cur.Rev
	}
	if curRev != prevRev {
		return ErrEpochMismatch
	}
	hwPath := strings.TrimSuffix(path, ".json") + ".epoch"
	hwEpoch, hwRev := readHighWater(hwPath)
	if next == nil {
		if cur == nil {
			return nil
		}
		hw := strconv.FormatUint(max(hwEpoch, cur.Epoch), 10) + " " + strconv.FormatUint(max(hwRev, cur.Rev), 10)
		if err := os.WriteFile(hwPath, []byte(hw), 0o644); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		f.recordHold(cur, time.Now().UTC())
		return nil
	}
	if cur == nil {
		if next.Epoch <= hwEpoch {
			next.Epoch = hwEpoch + 1
		}
		next.Rev = hwRev + 1
	} else {
		next.Rev = cur.Rev + 1
	}
	if err := writeClaim(path, next); err != nil {
		return err
	}
	// A replacement ends a lease. If an attached process died without
	// releasing, its end time is unknown and must not be invented.
	if cur != nil && cur.Epoch != next.Epoch && cur.Mode != ModeAttached {
		f.recordHold(cur, next.AcquiredAt)
	}
	return nil
}

// readHighWater reads the sidecar kept across deletion: "<epoch> <rev>". A
// sidecar from before revisions holds the epoch alone.
func readHighWater(path string) (epoch, rev uint64) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, 0
	}
	f := strings.Fields(string(b))
	if len(f) > 0 {
		epoch, _ = strconv.ParseUint(f[0], 10, 64)
	}
	if len(f) > 1 {
		rev, _ = strconv.ParseUint(f[1], 10, 64)
	}
	return epoch, rev
}

func withDirLock(dir string, fn func() error) error {
	_, err := withLock(dir, func() (*Claim, error) { return nil, fn() })
	return err
}

// ReclaimedClaim records one claim removed by lifecycle reclamation (story
// closure, sprint end, or `--stories-closed` backfill).
type ReclaimedClaim struct {
	Claim  *Claim
	Key    string
	Reason string
}

// ReclaimClaims removes every claim in dir matched by match, regardless of
// holder or ModeAnnounce, while preserving each key's .epoch high-water fence
// and leaving live kernel-locked ModeAttached holds untouched.
func ReclaimClaims(dir string, match func(*Claim) (reason string, ok bool)) ([]ReclaimedClaim, error) {
	if dir == "" {
		dir = DefaultDir()
	}
	if match == nil {
		return nil, nil
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return nil, nil
	}
	var out []ReclaimedClaim
	b := fileBackend{dir: dir}
	err := withDirLock(dir, func() error {
		claims, err := listFiles(dir)
		if err != nil {
			return err
		}
		for _, c := range claims {
			reason, ok := match(c)
			if !ok {
				continue
			}
			if c.Mode == ModeAttached {
				if _, held := lockfile.Owner(keyedLockPath(dir, c.Address())); held {
					continue
				}
			}
			key := c.key()
			if err := b.commitLocked(key, c.Rev, nil); err != nil {
				if errors.Is(err, ErrEpochMismatch) {
					continue
				}
				return err
			}
			out = append(out, ReclaimedClaim{Claim: c, Key: key, Reason: reason})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
