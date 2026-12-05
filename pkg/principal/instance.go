// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package principal

// Instance identity for a session: claim it once, then stop saying who you
// are.
//
// This file is where the two halves of the contract meet. pkg/fleet owns the
// instance RECORD (UUID, frozen family, label, mailbox watermark) and stays a
// leaf; pkg/room owns the one-live-owning-session CLAIM. Neither may import
// the other's concerns, and pkg/principal already imports both — it is the
// package whose whole job is "who is this process" — so the glue belongs here
// and nowhere else. No new store and no new transport: a claim is a room card
// and an identity is a URN, exactly as they already were for agents.
//
// # Why "once" is the point
//
// An external harness — an operator's Claude Code window, a Codex run — is not
// launched by bashy, so nothing stamps its identity into its environment for
// it. Before this, every single command it ran had to re-assert `--as NAME`,
// and a command that forgot was either refused or, worse, attributed to the
// OS login. Establishing the instance once and exporting its URN makes the
// identity ambient for the rest of the session, which is what the acceptance
// criterion "external identity works without repeated --as" asks for.
//
// # Why child commands are not competitors
//
// A session is a conversation, not a process. The harness shells out a fresh
// short-lived `bashy` per turn, so pids differ constantly while the owner does
// not. The claim is therefore decided on the session digest (see
// room.ClaimSession): same digest, same owner, however many pids. A DIFFERENT
// digest against a live incumbent is a second driver for one context, and that
// is refused — across repositories, because the room is host-global and the
// claim does not live in a checkout (#1245).

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

// InstanceEnv is the fallback by which a session names its instance when it
// has not exported a full URN. BASHY_PRINCIPAL is still preferred: it is one
// variable that says both the kind and the name, so it cannot disagree with
// itself.
const InstanceEnv = "BASHY_INSTANCE"

// ErrNoInstance reports that this process is not running as an instance.
//
// It is distinct from "the instance is unknown". Not having claimed one is the
// ordinary state of a plain host command and is nobody's mistake; naming a
// UUID that has no record is a real error, and conflating them would tell
// every `bashy ls` that its identity was broken.
var ErrNoInstance = errors.New("principal: this session has not claimed an instance")

// InstanceClaim is what a session presents to take or keep ownership.
type InstanceClaim struct {
	// Session is the one-way digest of the stable tool-session identifier
	// (bus.HashSessionClaim). It is the thing compared; the raw vendor session
	// id must never reach a room card.
	Session string
	// OwnerPID is the long-lived harness process, when known. Short-lived child
	// commands are its descendants.
	OwnerPID int
	// Cwd is the checkout this session is working in. RECORDED, never
	// compared: it is what makes a cross-repo refusal legible ("already owned
	// by a session in <other repo>") without ever becoming part of the identity
	// — the moment the claim depended on the directory, two repos would each
	// think they owned the conversation.
	Cwd  string
	Mode string
	Role string
	Task string
}

// InstanceURN is the canonical identifier of an instance: an AGENT principal
// whose name is the instance UUID.
//
// It reuses KindAgent rather than introducing an "instance" kind. An instance
// IS an agent — it is what an agent configuration looks like while somebody is
// talking to it — and the UUID in the name is already what distinguishes one
// conversation from another. A new kind would have had to be taught to every
// resolver and every stored principal string to say nothing more than this
// does.
//
// It returns "" for a non-UUID, so a label or nickname can never be dressed up
// as an instance identity: a label is reusable and must not address mail.
func InstanceURN(id string) string {
	canonical, err := fleet.ParseInstanceUUID(id)
	if err != nil {
		return ""
	}
	return URN(KindAgent, canonical, LocalOwner)
}

// SelfInstanceUUID reports the instance UUID this process is running as,
// reading BASHY_PRINCIPAL first and BASHY_INSTANCE second.
//
// A BASHY_PRINCIPAL naming an agent counts as an instance only when its name
// is a UUID. That is the whole distinction between the two: `dhnt:agent/esme`
// names a configuration (and keeps its existing meaning for every legacy
// agent, which this migration must not disturb), while
// `dhnt:agent/<uuid>` names one conversation on it.
func SelfInstanceUUID() (string, bool) {
	if urn := strings.TrimSpace(os.Getenv("BASHY_PRINCIPAL")); urn != "" {
		if kind, name, _, err := ParseURN(urn); err == nil && kind == KindAgent {
			if id, err := fleet.ParseInstanceUUID(name); err == nil {
				return id, true
			}
		}
	}
	// Only a well-formed instance id counts (Sprint 791): normalised to the
	// lower-case UUID, an "instance/" prefix accepted, anything else ignored, so
	// every package compares the same spelling.
	if id, ok := instanceID(os.Getenv(InstanceEnv)); ok {
		return id, true
	}
	return "", false
}

// SelfInstance resolves the instance this session established.
//
// This is the "no repeated --as" path: a surface that needs to know who is
// speaking calls this instead of requiring a flag. A session that never
// claimed one gets ErrNoInstance and the caller falls back to its existing
// agent/person resolution — nothing is broken for the legacy identities, which
// is a requirement of this migration, not a courtesy.
func SelfInstance(store *fleet.InstanceStore) (fleet.Instance, error) {
	id, ok := SelfInstanceUUID()
	if !ok {
		return fleet.Instance{}, ErrNoInstance
	}
	if store == nil {
		store = fleet.NewInstanceStore("")
	}
	return store.Resume(id)
}

// ClaimInstance takes or keeps the single live ownership of an instance in
// the default (host) store. See ClaimInstanceIn; a parked context is
// re-admitted against its family cap.
func ClaimInstance(inst fleet.Instance, claim InstanceClaim) error {
	_, err := ClaimInstanceIn(nil, inst, claim, true)
	return err
}

// ClaimInstanceIn takes or keeps the single live ownership of an instance.
//
// Granted when the instance is unowned, when its previous owner's process is
// gone, or when the CALLER IS THE SAME SESSION — which is how a per-turn child
// command keeps working without re-taking anything. Refused with
// *room.ErrLive when another live session owns it.
//
// inst is only the caller's snapshot: the claim is decided and taken under
// the store lock on the PERSISTED record (fleet.InstanceStore.Admit), so a
// retirement or park that landed after the snapshot refuses it, and a guarded
// retire/park that runs after it sees the owner. A parked record is refused
// with fleet.ErrInstanceParked unless unpark, which re-admits it against the
// family cap. The returned instance is the persisted record.
func ClaimInstanceIn(store *fleet.InstanceStore, inst fleet.Instance, claim InstanceClaim, unpark bool) (fleet.Instance, error) {
	if strings.TrimSpace(inst.UUID) == "" {
		return fleet.Instance{}, fmt.Errorf("principal: an instance claim requires a UUID")
	}
	if strings.TrimSpace(claim.Session) == "" {
		return fleet.Instance{}, room.ErrNoSessionClaim
	}
	if !inst.Active() {
		return fleet.Instance{}, fmt.Errorf("principal: instance %s is retired and cannot be claimed", inst.UUID)
	}
	if store == nil {
		store = fleet.NewInstanceStore("")
	}
	// acquired is set only when this attempt TOOK the claim (the session did
	// not already hold it), so a failure after the claim — persisting the
	// un-park — releases exactly that and never a claim held before the call.
	var acquired *fleet.Instance
	rec, err := store.Admit(inst.UUID, unpark, func(rec fleet.Instance) error {
		owner, owned := InstanceOwner(rec)
		if err := claimSession(rec, claim); err != nil {
			return err
		}
		if !owned || owner.SessionClaim != claim.Session {
			acquired = &rec
		}
		return nil
	})
	if err != nil && acquired != nil {
		ReleaseInstance(*acquired, claim.Session)
	}
	return rec, err
}

func claimSession(inst fleet.Instance, claim InstanceClaim) error {
	binding := ""
	if len(inst.Bindings) > 0 {
		binding = inst.Bindings[0]
	}
	tool, model, _ := strings.Cut(binding, ":")
	card := room.Card{
		ID:           inst.ClaimID(),
		Principal:    InstanceURN(inst.UUID),
		Tool:         tool,
		Model:        model,
		Binding:      binding,
		Nick:         inst.Label,
		Mode:         claim.Mode,
		Role:         claim.Role,
		Task:         claim.Task,
		SessionClaim: claim.Session,
		OwnerPID:     claim.OwnerPID,
		PID:          claim.OwnerPID,
		Cwd:          claim.Cwd,
	}
	if card.PID == 0 {
		card.PID = os.Getpid()
	}
	if err := room.ClaimSession(card); err != nil {
		var live *room.ErrLive
		if errors.As(err, &live) {
			return fmt.Errorf("%w: %s", err, competingOwnerDetail(inst))
		}
		return err
	}
	return nil
}

// ReleaseInstance gives up ownership held by this session. Releasing one you
// do not hold is a no-op.
func ReleaseInstance(inst fleet.Instance, sessionClaim string) {
	room.ReleaseSession(inst.ClaimID(), sessionClaim)
}

// InstanceOwner reports the live owning session of an instance, if any.
func InstanceOwner(inst fleet.Instance) (room.Card, bool) {
	return room.SessionOwner(inst.ClaimID())
}

// competingOwnerDetail says WHERE the incumbent is working, because the
// commonest form of this refusal is one operator driving the same instance
// from two checkouts and the only useful next question is "which other one".
func competingOwnerDetail(inst fleet.Instance) string {
	owner, ok := room.SessionOwner(inst.ClaimID())
	if !ok {
		return "another session owns it"
	}
	where := strings.TrimSpace(owner.Cwd)
	if where == "" {
		where = "an unreported directory"
	}
	label := strings.TrimSpace(inst.Label)
	if label == "" {
		label = inst.UUID
	}
	return fmt.Sprintf("%s is already driven by a live session in %s; hand off or open a new instance", label, where)
}

// instanceID normalises an instance id: optional "instance/" prefix, a UUID
// in any case, returned lower-case.
func instanceID(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	// The same spellings bus.ExplicitInstanceID accepts, in any case.
	for _, prefix := range []string{"@instance/", "instance/", "instance:", "dhnt:agent/", "@"} {
		if len(raw) >= len(prefix) && strings.EqualFold(raw[:len(prefix)], prefix) {
			raw = raw[len(prefix):]
			break
		}
	}
	if raw == "" {
		return "", false
	}
	id, err := fleet.ParseInstanceUUID(raw)
	return id, err == nil
}

// InstanceID is instanceID for other packages: the normalised instance UUID a
// name or address denotes, if it denotes one.
func InstanceID(raw string) (string, bool) { return instanceID(raw) }
