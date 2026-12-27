package coord

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/principal"
)

// Waiter is a bounded request in the host-local claim ledger. Order in the
// ledger is FIFO, including overlapping path/member sets. It grants no authority.
type Waiter struct {
	PathNames  []PathName    `json:"path_names,omitempty"`
	ID         string        `json:"id"`
	Ref        Ref           `json:"ref"`
	Kind       Kind          `json:"kind"`
	Members    []string      `json:"members,omitempty"`
	Holder     principal.Ref `json:"holder"`
	Intent     string        `json:"intent,omitempty"`
	EnqueuedAt time.Time     `json:"enqueued_at"`
	ExpiresAt  time.Time     `json:"expires_at"`
	// Locked says that who waits keeps a kernel lock at waitLock while it does.
	Locked bool `json:"locked,omitempty"`
}

type QueueRow struct {
	Waiter
	Position int    `json:"position"`
	Reason   string `json:"reason"`
	Blocker  *Claim `json:"blocker,omitempty"`
	Ahead    string `json:"ahead,omitempty"`
}

var ErrQueueCanceled = errors.New("claim: wait ticket canceled or expired")

type QueueBlocked struct {
	ID     string
	Waiter Waiter
}

func (e *QueueBlocked) Error() string { return "claim: waiting behind ticket " + e.ID }

// Existing auto-acquisition guards distinguish Conflict from an unavailable
// ledger (which they intentionally fail open). A queued refusal is a real
// conflict, not a storage outage; keep that contract without inventing a hold.
func (e *QueueBlocked) Unwrap() error {
	w := e.Waiter
	return &Conflict{Queue: &w, Claim: &Claim{Kind: w.Kind.Name, Resource: w.Ref.Name, Members: w.Members, PathNames: w.PathNames, Holder: w.Holder, Intent: w.Intent, AcquiredAt: w.EnqueuedAt}}
}

// queue files share claims.lock; the non-json suffix prevents legacy claim
// readers from mistaking tickets for grants. Malformed queues fail closed. The
// ticket of a process that was killed while it waited is not among the rows.
func readQueue(dir string) ([]Waiter, error) {
	b, err := os.ReadFile(filepath.Join(dir, "waiters.queue"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rows []Waiter
	if err := json.Unmarshal(b, &rows); err != nil {
		return nil, fmt.Errorf("claim queue: %w", err)
	}
	live := rows[:0]
	for _, w := range rows {
		if w.Locked {
			if _, waits := lockfile.Owner(waitLock(dir, w.ID)); !waits {
				_ = os.Remove(waitLock(dir, w.ID))
				continue
			}
		}
		live = append(live, w)
	}
	return live, nil
}

// waitLock is held by the process that waits with the ticket id.
func waitLock(dir, id string) string { return filepath.Join(dir, "waiter-"+id+".lock") }

func writeQueue(dir string, rows []Waiter) error {
	b, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	p := filepath.Join(dir, "waiters.queue")
	if err := os.WriteFile(p+".tmp", b, 0600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}
func (w Waiter) party() party {
	return party{paths: w.PathNames, kind: w.Kind, name: w.Ref.Name, members: w.Members, set: w.Ref.Kind != w.Kind.Name}
}

// enqueue adds a ticket to the queue. It is good until the deadline, or until
// leave is called or this process ends.
func (s store) enqueue(sp acquireSpec, deadline time.Time) (id string, leave func(), err error) {
	ref := mapBare(normRef(sp.req.Ref))
	k := effectiveKind(ref)
	members, err := resolveMembers(k, ref, sp.req.Members)
	if sp.legacy {
		ref = Ref{Kind: kindRepo}
		k = effectiveKind(ref)
		members = sp.req.Members
		if members == nil {
			members = sp.roots
		}
		err = nil
	}
	if err != nil {
		return "", nil, err
	}
	if !sp.legacy && ref.Name == "" {
		return "", nil, fmt.Errorf("claim: resource name is required")
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", nil, err
	}
	id = hex.EncodeToString(raw[:])
	var lock *lockfile.Lock
	leave = func() {
		_ = CancelWait(s.dir, id, sp.req.Holder)
		if lock != nil {
			_ = lock.Release()
			_ = os.Remove(waitLock(s.dir, id))
		}
	}
	err = withDirLock(s.dir, func() (err error) {
		if lock, err = lockfile.TryAcquire(waitLock(s.dir, id), lockfile.Holder{Name: sp.req.Holder.Name, PID: os.Getpid()}); err != nil {
			return err
		}
		rows, err := readQueue(s.dir)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		live := rows[:0]
		for _, w := range rows {
			if now.Before(w.ExpiresAt) {
				live = append(live, w)
			}
		}
		live = append(live, Waiter{ID: id, Ref: ref, Kind: k, Members: members, PathNames: sp.req.pathNames, Holder: sp.req.Holder, Intent: sp.req.Intent, EnqueuedAt: now, ExpiresAt: deadline, Locked: true})
		return writeQueue(s.dir, live)
	})
	if err != nil {
		leave()
		return "", nil, err
	}
	return id, leave, nil
}

// CancelWait removes only the caller's ticket. It never releases a grant.
func CancelWait(dir, id string, holder principal.Ref) error {
	return withDirLock(dir, func() error {
		rows, err := readQueue(dir)
		if err != nil {
			return err
		}
		for i, w := range rows {
			if w.ID == id {
				if !sameHolder(w.Holder, holder) {
					return fmt.Errorf("claim: wait ticket belongs to another owner")
				}
				return writeQueue(dir, append(rows[:i], rows[i+1:]...))
			}
		}
		return nil
	})
}

// queueTurn runs INSIDE the file backend acquisition transaction. A non-waiting
// newcomer cannot jump the queue. Existing holders may still refresh/release.
func (s store) queueTurn(id string, want party, now time.Time) error {
	rows, err := readQueue(s.dir)
	if err != nil {
		return err
	}
	if id != "" {
		found := false
		for _, w := range rows {
			if w.ID == id && now.Before(w.ExpiresAt) {
				found = true
			}
		}
		if !found {
			return ErrQueueCanceled
		}
	}
	for _, w := range rows {
		if !now.Before(w.ExpiresAt) {
			continue
		}
		if w.ID == id {
			return nil
		}
		if kindsConflict(want, w.party()) {
			return &QueueBlocked{ID: w.ID, Waiter: w}
		}
	}
	return nil
}

// Queue reports current holders and earlier conflicting tickets from one locked
// snapshot. Expired tickets are omitted; unknown holders remain blockers.
func Queue(dir string) ([]QueueRow, error) {
	out := []QueueRow{}
	err := withDirLock(dir, func() error {
		rows, err := readQueue(dir)
		if err != nil {
			return err
		}
		claims, err := listFiles(dir)
		if err != nil {
			return err
		}
		now := time.Now()
		for _, w := range rows {
			if !now.Before(w.ExpiresAt) {
				continue
			}
			row := QueueRow{Waiter: w, Position: 1, Reason: "ready; awaiting acquisition"}
			for _, prior := range out {
				if kindsConflict(w.party(), prior.Waiter.party()) {
					row.Position++
					if row.Ahead == "" {
						row.Ahead = prior.ID
						row.Reason = "earlier conflicting ticket"
					}
				}
			}
			for _, c := range claims {
				if !c.Stale(now) && kindsConflict(w.party(), claimParty(c)) {
					row.Blocker = c
					row.Reason = "held by " + c.Holder.Name
					break
				}
			}
			out = append(out, row)
		}
		return nil
	})
	return out, err
}

func (s store) attachedWait(ctx context.Context, r Request) (Grant, *lockfile.Lock, error) {
	r = r.Prepare()
	deadline := time.Now().Add(r.Wait)
	wait := r.Wait
	if wait > 0 && r.Force {
		return Grant{}, nil, fmt.Errorf("claim: --force cannot join a queue")
	}
	r.Wait = 0 // every kernel-lock attempt is nonblocking and context cancellable
	id := ""
	if wait > 0 {
		if customBackend(mapBare(normRef(r.Ref)).Kind) != nil {
			return Grant{}, nil, fmt.Errorf("claim: queued attached holds require the host-local backend")
		}
		ticket, leave, err := s.enqueue(acquireSpec{req: r}, deadline)
		if err != nil {
			return Grant{}, nil, err
		}
		id = ticket
		defer leave()
	}
	for {
		if err := ctx.Err(); err != nil {
			return Grant{}, nil, err
		}
		lapsed := func(err error) bool {
			return id != "" && errors.Is(err, ErrQueueCanceled) && !time.Now().Before(deadline)
		}
		if err := withDirLock(s.dir, func() error { _, err := s.checkTicket(id); return err }); err != nil {
			if lapsed(err) {
				// Our own ticket lapsed at the deadline: the wait ran out.
				// Answer as a non-waiting attempt would (see acquireWait).
				return s.acquireAttachedTicket(r, "")
			}
			return Grant{}, nil, err
		}
		g, l, err := s.acquireAttachedTicket(r, id)
		if lapsed(err) {
			g, l, err = s.acquireAttachedTicket(r, "")
		}
		var conflict *Conflict
		var queued *QueueBlocked
		if err == nil || wait <= 0 || (!errors.As(err, &conflict) && !errors.As(err, &queued)) || !time.Now().Before(deadline) {
			return g, l, err
		}
		select {
		case <-ctx.Done():
			return Grant{}, nil, ctx.Err()
		case <-time.After(min(100*time.Millisecond, time.Until(deadline))):
		}
	}
}

// checkTicket is called under claims.lock, including the grant transaction.
func (s store) checkTicket(id string) (time.Time, error) {
	if id == "" {
		return time.Time{}, nil
	}
	rows, err := readQueue(s.dir)
	if err != nil {
		return time.Time{}, err
	}
	for _, w := range rows {
		if w.ID == id && time.Now().Before(w.ExpiresAt) {
			return w.EnqueuedAt, nil
		}
	}
	return time.Time{}, ErrQueueCanceled
}
