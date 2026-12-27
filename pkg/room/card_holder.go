// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package room

// ONE LIVENESS RULE for every card, because the board has four entry points
// into the same files.
//
// A card names two processes. PID is whoever wrote it last, which for an agent
// session is the per-turn child command and is therefore dead between turns.
// OwnerPID is the stable harness that owns the conversation. Members, Join and
// LeavePID each judged a card on PID alone while ClaimSession judged it on
// OwnerPID, so the gap between two turns of a live conversation was a window in
// which the board declared the conversation dead: Members DELETED the claim,
// Join overwrote it, and a departing child's Leave evicted it. A claim that is
// gone refuses nobody, which is how one instance came to have two live drivers.
//
// The holder of a session claim is therefore the OWNER when one is recorded,
// and only otherwise the writer. Every path below asks these three functions and nothing else.

// holderPID is the process whose liveness decides whether a card is held.
//
// The owner rule is for SESSION CLAIMS, whose writer is a per-turn child. A
// card without a session claim is held by the process that wrote it: an inbox
// watcher records its parent as OwnerPID, and judging it on that parent kept
// an exited watcher on the board, and refused its own Leave, for as long as
// the parent shell lived.
func holderPID(c Card) int {
	if c.OwnerPID != 0 && c.SessionClaim != "" {
		return c.OwnerPID
	}
	return c.PID
}

// cardAlive reports whether a card is still held.
//
// A card with neither pid is NOT live. That is the safe direction: it cannot
// prove an owner, and an unprovable owner must not fence out a newcomer
// forever.
//
// Liveness alone is not identity: a pid is only the holder while the process
// that STARTED at the recorded time (HolderStart) still wears it. A recycled
// pid is a stranger answering for a dead holder, and treating it as the
// holder is the same defect as the zombie — a claim that fences forever on
// a process that no longer exists.
func cardAlive(c Card) bool {
	pid := holderPID(c)
	if pid == 0 || !PidAlive(pid) {
		return false
	}
	if c.HolderStart != "" {
		if start, ok := pidStart(pid); ok && start != c.HolderStart {
			return false
		}
	}
	return true
}

// heldByOtherThan reports whether a LIVE card is held by somebody other than
// pid — the single question "may I write or remove this card?" reduces to.
//
// A stale card is not held by anybody, so it stays reclaimable: the repair must
// not turn "fence the living" into "never reclaim the dead".
func heldByOtherThan(c Card, pid int) bool {
	return cardAlive(c) && holderPID(c) != pid
}

// PIDStart is the kernel's start time for pid, in the same opaque encoding
// HolderStart records. A caller that keys something on a process pairs it with
// the pid, so a recycled pid is never mistaken for the process it replaced.
func PIDStart(pid int) (string, bool) { return pidStart(pid) }

// processOwned reports that pid is known to run under this account.
func processOwned(pid int) bool {
	mine, _ := processOwner(pid)
	return mine
}

// LocalOwner reports whether the recorded holder is a live process of
// this OS account. A card's Principal can instead be an agent instance.
func LocalOwner(c Card) bool {
	pid := holderPID(c)
	if c.HolderStart == "" || !PidAlive(pid) || !processOwned(pid) {
		return false
	}
	start, ok := pidStart(pid)
	return ok && start == c.HolderStart
}
