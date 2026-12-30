package weave

import (
	"context"
	"crypto/subtle"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/room"
)

// StartSprintOwner brings up a durable session for a sprint's owner, so the
// seat is REACHABLE from the moment the sprint starts rather than from whenever
// somebody first happens to write to it.
//
// # Why a seam and not an import
//
// The session is a foreman session (pkg/foreman), and foreman pulls pkg/dag.
// meet already solves this exact shape with injected host seams —
// StartRoomSecretary, StartPermanentRole, ValidateRoomSecretary — wired once in
// bashy's agentos. Following that keeps weave's import graph where it is and
// puts the composition in the one place that already does composition.
//
// A nil seam means the host did not wire managed delivery. It is an error only
// when the operator explicitly supplied an instruction.
var StartSprintOwner func(context.Context, SprintOwnerRequest) (SprintOwnerSession, error)

// StopSprintOwner tears that session down. An owner session outliving its
// sprint is a leak with a model attached.
var StopSprintOwner func(context.Context, SprintOwnerRequest) error

// SprintOwnerRequest is what the host needs to run, or stop, an owner.
type SprintOwnerRequest struct {
	Sprint int64
	// Env must be applied to the launched manager process, never to its brief or logs.
	Env map[string]string `json:"-"`
	// Owner is the fleet agent name. It is already validated as registered by
	// the time this is called.
	Owner string
	// Brief is the operator's opening instruction. Empty means no managed
	// session is requested.
	Brief    string
	Cwd      string
	Duration time.Duration
}

// SprintOwnerSession identifies the managed session that accepted the
// instruction. Transport is re-measured by weave before success is reported.
type SprintOwnerSession struct {
	ID        string
	Reused    bool
	Transport room.OwnerTransport
}

// ensureSprintOwnerSession delivers one explicit instruction to a managed
// owner session. An instruction is a requested side effect, so failure is an
// error rather than an advisory attached to an otherwise-successful start.
func ensureSprintOwnerSession(ctx context.Context, id int64, owner, brief, cwd string, duration time.Duration, leaseToken ...string) (note string, launched bool, err error) {
	owner = strings.TrimSpace(owner)
	if owner == "" || strings.TrimSpace(brief) == "" {
		return "", false, nil
	}
	if StartSprintOwner == nil {
		return "", false, fmt.Errorf("managed sprint-manager launch is not wired")
	}
	req := SprintOwnerRequest{Sprint: id, Owner: owner, Brief: brief, Cwd: cwd, Duration: duration}
	var raw string
	if len(leaseToken) > 0 {
		raw = leaseToken[0]
	} else {
		var err error
		raw, err = sprintInstructionLeaseToken(id, owner)
		if err != nil {
			return "", false, err
		}
	}
	req.Env = map[string]string{}
	if raw != "" {
		req.Env[sprintLeaseTokenEnv] = raw
	}
	if dir, e := sprintStoreDir(); e == nil {
		if q, e := readWeaveQueue(dir); e == nil {
			if s := findWeaveStory(q, id); s != nil {
				req.Env["BASHY_MINT_SPRINT"] = s.UUID
				req.Brief = applySprintDirectives(req.Brief, s.ID, s.Directives)
			}
		}
	}
	session, err := StartSprintOwner(ctx, req)
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(session.ID) == "" {
		return "", !session.Reused, fmt.Errorf("manager launcher returned no managed session id")
	}
	transport, why := room.OwnerTransportFor(owner)
	if transport != room.TransportManaged {
		return "", !session.Reused, fmt.Errorf("manager session %s did not publish managed inbox delivery for %s: %s", session.ID, owner, why)
	}
	if c, ok := room.PeekMember(session.ID); ok {
		line, _, _ := strings.Cut(brief, "\n")
		label := []rune(strings.Join(strings.Fields(line), " "))
		if err := room.SetAssignment(c, id, string(label[:min(len(label), 80)])); err != nil {
			return "", !session.Reused, err
		}
	}
	verb := "started"
	if session.Reused {
		verb = "reused"
	}
	return fmt.Sprintf("; %s manager session %s (%s)", verb, session.ID, transport), !session.Reused, nil
}

// releaseSprintOwnerSession stops the owner's session when the sprint is over.
// Best effort by design: a sprint must be able to end even if the teardown
// cannot, and a failure to stop is reported rather than blocking the end.
func releaseSprintOwnerSession(ctx context.Context, id int64, owner, cwd string) string {
	owner = strings.TrimSpace(owner)
	if owner == "" || StopSprintOwner == nil {
		return ""
	}
	if err := retireSprintOwnerSession(ctx, id, owner, cwd); err != nil {
		return fmt.Sprintf("; could not stop %s's session (%v)", owner, err)
	}
	// The terminal board write deliberately retained a still-live manager.
	// Reconcile again after its session has actually stopped.
	if dir, err := sprintStoreDir(); err == nil {
		_ = withWeaveQueueLock(dir, func(*weaveQueue) error { return nil })
	}
	return fmt.Sprintf("; stopped %s's session", owner)
}

// retireSprintOwnerSession is the ownership-transfer gate. A deterministic
// sprint session cannot remain authoritative under the old identity after the
// record names a new one, so transfer refuses unless the old session is stopped.
func retireSprintOwnerSession(ctx context.Context, id int64, owner, cwd string) error {
	owner = strings.TrimSpace(owner)
	if owner == "" || StopSprintOwner == nil {
		return nil
	}
	return StopSprintOwner(ctx, SprintOwnerRequest{Sprint: id, Owner: owner, Cwd: cwd})
}

// isCurrentOwnerManagedSession detects whether the calling process is running
// inside the current owner's managed session for sprint id.
//
// A managed owner session carries the lease token in BASHY_SPRINT_LEASE_TOKEN
// (sprint_owner_session.go starts it with req.Env); a caller holding the token
// that seals the current lease, or the owner's saved token, is that session.
func isCurrentOwnerManagedSession(id int64, before *weaveStory, owner string) bool {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return false
	}

	if raw := strings.TrimSpace(os.Getenv(sprintLeaseTokenEnv)); raw != "" {
		rawHash := sprintLeaseTokenHash(raw)
		if before != nil && before.Lease != nil && before.Lease.TokenHash != "" {
			holder := strings.TrimSpace(before.Lease.Holder)
			if holder == "" || strings.EqualFold(holder, owner) {
				if subtle.ConstantTimeCompare([]byte(rawHash), []byte(before.Lease.TokenHash)) == 1 {
					return true
				}
			}
		}
		if saved := readSprintLeaseToken(id, owner); saved != "" {
			if subtle.ConstantTimeCompare([]byte(raw), []byte(saved)) == 1 {
				return true
			}
		}
	}

	return false
}

func sprintOwnerSelfStopError(id int64, currentOwner, newOwner string) error {
	return fmt.Errorf("cannot transfer sprint #%d manager from %s to %s: seat change from inside the owner's session would stop itself; identity should be chosen at sprint start", id, currentOwner, newOwner)
}
