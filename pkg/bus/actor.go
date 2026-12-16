package bus

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
)

const identityRefusalTopic = "identity.refusal"

// CurrentSessionClaim is injected by the Bashy host. It returns the raw stable
// tool-session identifier inherited by this process for the named fleet agent.
// The value is hashed before comparison and is never persisted or rendered.
var CurrentSessionClaim func(agentName string) string

// FleetAgentLookup resolves a registered fleet agent's Tool/Model binding so
// unclaimed-seat admission can verify that an ancestor session card matches
// both tool AND model (never tool alone).
var FleetAgentLookup = func(name string) (fleet.Agent, bool) {
	return fleet.New().Agent(name)
}

// HashSessionClaim returns the one-way representation stored in a room card.
// Hosts use this helper when registering a watcher or interactive session.
func HashSessionClaim(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(raw))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ResolveAuthoredActor resolves the accountable sender of a manually authored
// coordination message. Unlike BoardIdentity (which also supports public board
// reads), this path treats a launcher-stamped agent principal as authoritative
// and requires an unattributed external harness to prove its live session claim.
func ResolveAuthoredActor(explicit string) (string, error) {
	requested := strings.TrimSpace(explicit)
	adoptAdHocIdentity(requested)
	stamp := strings.TrimSpace(os.Getenv("BASHY_PRINCIPAL"))
	if id, ok, err := authoredInstanceID(requested, stamp); err != nil {
		return "", err
	} else if ok {
		return resolveInstanceActor(id, requested)
	}
	if self, ok := agentNameFromPrincipal(stamp); ok {
		if requested != "" {
			claimed := resolveBoardName(requested)
			if !strings.EqualFold(self, claimed) {
				return "", authoredActorRefusal(claimed, self,
					fmt.Sprintf("authenticated agent %q cannot author as %q", self, claimed))
			}
		}
		return resolveRegisteredActorClaim(self, self)
	}

	if DetectHarness != nil {
		if tool, detected := DetectHarness(); detected {
			if requested == "" {
				return "", fmt.Errorf("authored communication: %w: running under %s with no claimed agent identity\n%s",
					ErrUnattributed, tool, unattributedSessionGuidance())
			}
			claimed, registered := resolveAgentName(requested)
			if !registered {
				// A HUMAN speaking as themselves from inside an agent session is
				// the case BoardIdentity already documents and tells people to
				// use — "a human meaning to speak as themselves here passes
				// --as <name>" — and it was refused here, so the two halves of
				// one rule disagreed.
				//
				// The contract this guard implements is about AGENT names: an
				// agent harness must not author as a different registered agent.
				// A person is not an agent identity to impersonate, and for
				// non-agent names the OS account remains the trust boundary, as
				// the plain-host branch below already states. So a registered
				// person is allowed through and canonicalized.
				if addr, kind, ok := resolvePrincipalTarget(requested); ok && kind == TargetPerson {
					return addr, nil
				}
				return "", fmt.Errorf("authored communication: --as %q names no registered agent or person", requested)
			}
			return resolveRegisteredActorClaim(claimed, tool)
		}
	}

	// Public host-human behavior is unchanged. The OS login remains the trust
	// boundary for non-agent names. A registered agent name is still protected
	// by its live claim, even when the caller itself is a plain host process.
	actor, err := BoardIdentity(requested)
	if err != nil {
		return "", err
	}
	if registered, ok := resolveAgentName(actor); ok {
		return resolveRegisteredActorClaim(registered, loginName())
	}
	return actor, nil
}

// authoredInstanceID reports the instance an authored command speaks as: the
// one the principal/environment is stamped with, or one named by --as (UUID or
// NAME+N extension). A stamped instance cannot author as any other instance or
// generation.
func authoredInstanceID(requested, stamp string) (string, bool, error) {
	self := selfInstanceIDFromEnv(stamp)
	if requested == "" {
		return self, self != "", nil
	}
	if asID, asInstance := ExplicitInstanceID(requested); asInstance {
		if self != "" && !strings.EqualFold(self, asID) {
			return "", false, authoredActorRefusal(requested, self,
				fmt.Sprintf("instance %q cannot author as %q", self, requested))
		}
		return asID, true, nil
	}
	if _, _, isExt := ParseExtensionLabel(requested); isExt {
		inst, found, err := ResolveLiveInstanceByLabel(requested)
		if err != nil {
			return "", true, err
		}
		if !found {
			if self != "" {
				return "", true, authoredActorRefusal(requested, self,
					fmt.Sprintf("instance %q cannot author as %q", self, requested))
			}
			return "", true, fmt.Errorf("authored communication: --as %q names no live extension instance", requested)
		}
		if self != "" && !strings.EqualFold(self, inst.UUID) {
			return "", true, authoredActorRefusal(requested, self,
				fmt.Sprintf("instance %q cannot author as %q", self, requested))
		}
		return inst.UUID, true, nil
	}
	if self != "" {
		if selfInst, err := InstanceStoreFn().Get(self); err == nil && selfInst.Active() {
			r := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(requested), "@"))
			if strings.EqualFold(r, strings.TrimSpace(selfInst.Label)) ||
				(selfInst.Handle != "" && strings.EqualFold(r, strings.TrimSpace(selfInst.Handle))) {
				if liveInst, found, _ := ResolveLiveInstanceByLabel(r); !found || strings.EqualFold(liveInst.UUID, selfInst.UUID) {
					return self, true, nil
				}
			}
		}
		return "", false, authoredActorRefusal(requested, self,
			fmt.Sprintf("instance %q cannot author as %q", self, requested))
	}
	return "", false, nil
}

func selfInstanceIDFromEnv(stamp string) string {
	if kind, name, _, err := principal.ParseURN(stamp); err == nil && kind == principal.KindAgent {
		if id, err := fleet.ParseInstanceUUID(name); err == nil {
			return id
		}
	}
	if id, ok := principal.SelfInstanceUUID(); ok {
		inst, err := InstanceStoreFn().Get(id)
		if err != nil {
			return ""
		}
		if stamp == "" {
			return id
		}
		if name, ok := agentNameFromPrincipal(stamp); ok {
			if strings.EqualFold(name, inst.Label) || strings.EqualFold(name, inst.Family) ||
				strings.EqualFold(name, MainLineBase(inst.Label)) {
				return id
			}
		}
	}
	return ""
}

// resolveInstanceActor admits an authored command as an instance whose
// instance:<uuid> room card is held by this session. It needs no catalog agent
// name. An unowned instance the process declares (by its stamped principal) is
// taken on first use, as an unclaimed agent seat is; a seat held by another
// session is refused.
func resolveInstanceActor(id, requested string) (string, error) {
	inst, err := InstanceStoreFn().Get(id)
	if err != nil {
		return "", fmt.Errorf("authored communication: instance %s: %w", id, err)
	}
	if !inst.Active() {
		return "", fmt.Errorf("authored communication: instance %s is retired; open a new one with `bashy instance open`", inst.UUID)
	}
	addr := inst.MailAddress()
	if _, _, isExt := ParseExtensionLabel(inst.Label); isExt {
		addr = inst.Label
	}
	card, live, err := room.Find(inst.ClaimID())
	if err != nil {
		return "", fmt.Errorf("authored communication: inspect session claim for instance %s: %w", inst.UUID, err)
	}
	if live {
		if pID, pOk := ExplicitInstanceID(card.Principal); pOk && !strings.EqualFold(pID, inst.UUID) {
			return "", fmt.Errorf("authored communication: instance %s has no matching live session claim; claim %s is held by instance %s",
				inst.UUID, inst.ClaimID(), pID)
		}
	}
	if !live && strings.TrimSpace(inst.Label) != "" {
		for _, cid := range []string{room.AgentClaimID(inst.Label), inst.Label} {
			if labelCard, lLive, lerr := room.Find(cid); lerr == nil && lLive {
				pID, pOk := ExplicitInstanceID(labelCard.Principal)
				if pOk && !strings.EqualFold(pID, inst.UUID) {
					return "", fmt.Errorf("authored communication: instance %s has no matching live session claim; label %q is held by instance %s",
						inst.UUID, inst.Label, pID)
				}
				if pOk && strings.EqualFold(pID, inst.UUID) {
					card, live = labelCard, true
					break
				}
			}
		}
	}
	envClaim := strings.TrimSpace(os.Getenv("BASHY_SESSION_CLAIM"))
	hashed := HashSessionClaim(currentInstanceSession(inst))
	session := hashed
	if session == "" {
		session = envClaim
	}
	if live {
		if card.SessionClaim != "" {
			if (hashed != "" && subtle.ConstantTimeCompare([]byte(card.SessionClaim), []byte(hashed)) == 1) ||
				(envClaim != "" && subtle.ConstantTimeCompare([]byte(card.SessionClaim), []byte(envClaim)) == 1) {
				return addr, nil
			}
			if session != "" {
				return "", fmt.Errorf("authored communication: instance %s has no matching live session claim; it is driven by a live session in %s — hand off or open a new instance",
					inst.UUID, orUnreported(card.Cwd))
			}
		}
		anchor := card.OwnerPID
		if anchor <= 0 {
			anchor = card.PID
		}
		if anchor > 0 && processHasAncestor(anchor) {
			return addr, nil
		}
		return "", fmt.Errorf("authored communication: instance %s has no matching live session claim; it is driven by a live session in %s — hand off or open a new instance",
			inst.UUID, orUnreported(card.Cwd))
	}
	if DetectHarness != nil {
		if _, detected := DetectHarness(); detected {
			selfID := selfInstanceIDFromEnv(strings.TrimSpace(os.Getenv("BASHY_PRINCIPAL")))
			callerID, hasCaller := principal.SelfInstanceUUID()
			declared, hasDeclared := declaredAgentIdentity()
			selfMatches := selfID != "" && strings.EqualFold(selfID, inst.UUID)
			declaredMatches := hasDeclared && selfID == "" && (!hasCaller || strings.EqualFold(callerID, inst.UUID)) &&
				(strings.EqualFold(declared, inst.Label) || strings.EqualFold(declared, inst.UUID))
			if !selfMatches && !declaredMatches {
				return "", fmt.Errorf("authored communication: instance %s (%s) has no matching live session claim — export BASHY_AGENT=%s or run `bashy inbox --as %s --peek` in its session",
					inst.UUID, inst.Label, inst.Label, inst.Label)
			}
		}
	}
	anchor := os.Getppid()
	if anchor <= 1 {
		anchor = os.Getpid()
	}
	cwd, _ := os.Getwd()
	// Claimed against the PERSISTED record under the store lock: a retirement
	// or park that landed after the Get above refuses (or re-admits) it.
	if _, err := principal.ClaimInstanceIn(InstanceStoreFn(), inst, principal.InstanceClaim{
		Session: session, OwnerPID: anchor, Cwd: cwd, Mode: "authored",
		Task: "seat taken on first authored message",
	}, true); err != nil {
		return "", fmt.Errorf("authored communication: take instance %s: %w", inst.UUID, err)
	}
	return addr, nil
}

func orUnreported(cwd string) string {
	if cwd = strings.TrimSpace(cwd); cwd != "" {
		return cwd
	}
	return "an unreported directory"
}

// currentInstanceSession asks the host for the tool-session identifier. The
// hook is keyed by agent name, so an instance offers the names it can be known
// by — its label, then its bindings — and the first answer wins.
func currentInstanceSession(inst fleet.Instance) string {
	if CurrentSessionClaim == nil {
		return ""
	}
	for _, name := range append([]string{inst.Label}, inst.Bindings...) {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		if raw := strings.TrimSpace(CurrentSessionClaim(name)); raw != "" {
			return raw
		}
	}
	return ""
}

// VerifiedAgentSession requires an existing live seat. Unlike first-message
// admission it cannot claim a vacant name from an environment declaration.
func VerifiedAgentSession(canonical string) (room.Card, bool) {
	id := room.AgentClaimID(canonical)
	card, live := room.SessionOwner(id)
	if !live && id != canonical {
		card, live = room.SessionOwner(canonical)
	}
	if !live || card.Mode == "authored" || (card.Nick != "" && !strings.EqualFold(card.Nick, canonical)) {
		return room.Card{}, false
	}
	if card.SessionClaim != "" && CurrentSessionClaim != nil {
		if current := HashSessionClaim(CurrentSessionClaim(canonical)); current != "" {
			return card, subtle.ConstantTimeCompare([]byte(card.SessionClaim), []byte(current)) == 1
		}
	}
	anchor := card.OwnerPID
	if anchor <= 0 {
		anchor = card.PID
	}
	return card, processHasAncestor(anchor)
}

func resolveRegisteredActorClaim(actor, claimant string) (string, error) {
	canonical, registered := resolveAgentName(actor)
	if !registered {
		return "", fmt.Errorf("authored communication: actor %q is not a registered Bashy agent", actor)
	}
	claimID := room.AgentClaimID(canonical)
	card, live, err := room.Find(claimID)
	// A pre-contract inbox watcher used the raw fleet name as its room ID.
	// Keep that already-live claim authoritative until the process exits; every
	// new singleton card uses claimID, so the fallback naturally disappears.
	if err == nil && !live && claimID != canonical {
		card, live, err = room.Find(canonical)
	}
	if err != nil {
		return "", fmt.Errorf("authored communication: inspect session claim for %q: %w", canonical, err)
	}
	if live && card.SessionClaim != "" && CurrentSessionClaim != nil {
		current := HashSessionClaim(CurrentSessionClaim(canonical))
		if current != "" && subtle.ConstantTimeCompare([]byte(card.SessionClaim), []byte(current)) == 1 {
			return canonical, nil
		}
	}
	anchor := 0
	if live {
		anchor = card.OwnerPID
		if anchor <= 0 {
			anchor = card.PID
		}
	}
	if !live {
		// Nobody holds the seat. Admit taking it on first authored message when:
		//  (a) the process explicitly declared this identity via BASHY_AGENT
		//      (or its weave aliases), OR
		//  (b) an ancestor live room card was launched as this exact registered
		//      agent OR runs the exact matching tool AND model (never tool
		//      alone: several muse-* / claude-* seats share one tool, and an
		//      unknown or mismatched model on the card must be refused).
		if declared, ok := declaredAgentIdentity(); ok && strings.EqualFold(declared, canonical) {
			if err := takeAuthoredSeat(canonical, claimant); err != nil {
				return "", fmt.Errorf("authored communication: take seat %q: %w", canonical, err)
			}
			return canonical, nil
		}
		matched, mismatchReason := sessionMatchesUnclaimedAgent(canonical, claimant)
		if matched {
			if err := takeAuthoredSeat(canonical, claimant); err != nil {
				return "", fmt.Errorf("authored communication: take seat %q: %w", canonical, err)
			}
			return canonical, nil
		}
		if mismatchReason != "" {
			return "", authoredActorRefusal(canonical, claimant, mismatchReason)
		}
		reason := fmt.Sprintf("%s has no matching live session claim for %q, and nobody holds that seat — export BASHY_AGENT=%s in the agent's environment (the seat is then taken on its first message), open a dedicated instance with `bashy instance open %s`, or keep `bashy inbox --as %s --watch` running in that session",
			claimant, canonical, canonical, canonical, canonical)
		return "", authoredActorRefusal(canonical, claimant, reason)
	}
	if anchor <= 0 || !processHasAncestor(anchor) {
		mode := strings.TrimSpace(card.Mode)
		if mode == "" {
			mode = "session"
		}
		reason := fmt.Sprintf("%s has no matching live session claim for %q (seat held by live %s pid %d in %s) — open a separate instance with `bashy instance open %s` or address by instance UUID",
			claimant, canonical, mode, anchor, orUnreported(card.Cwd), canonical)
		return "", authoredActorRefusal(canonical, claimant, reason)
	}
	return canonical, nil
}

// sessionMatchesUnclaimedAgent checks whether an ancestor live room card proves
// this process belongs to canonical: either because the card was launched as
// canonical itself, or because it is a tool session card whose recorded Tool
// AND Model both match canonical's catalog binding. Tool-only or model-unknown
// cards are explicitly refused so one tool session can never post as a
// different model sharing the same harness.
func sessionMatchesUnclaimedAgent(canonical, claimant string) (bool, string) {
	members, err := room.Members()
	if err != nil || len(members) == 0 {
		return false, ""
	}
	claimID := room.AgentClaimID(canonical)
	ag, hasAgent := FleetAgentLookup(canonical)
	agTool := strings.TrimSpace(ag.Tool)
	agModel := strings.TrimSpace(ag.Model)

	var mismatchedModel, mismatchedAgent string
	unknownModel := false

	for _, c := range members {
		if strings.EqualFold(strings.TrimSpace(c.Mode), "shell") {
			continue
		}
		anchor := c.OwnerPID
		if anchor <= 0 {
			anchor = c.PID
		}
		if anchor <= 0 || !processHasAncestor(anchor) {
			continue
		}
		cid := strings.TrimSpace(c.ID)
		nick := strings.TrimSpace(c.Nick)
		if strings.EqualFold(cid, claimID) || strings.EqualFold(cid, canonical) || strings.EqualFold(nick, canonical) {
			return true, ""
		}
		if !hasAgent || agTool == "" {
			continue
		}
		cardTool := strings.TrimSpace(c.Tool)
		cardModel := strings.TrimSpace(c.Model)
		if b := strings.TrimSpace(c.Binding); b != "" {
			if bt, bm, ok := strings.Cut(b, ":"); ok {
				if cardTool == "" {
					cardTool = strings.TrimSpace(bt)
				}
				if cardModel == "" {
					cardModel = strings.TrimSpace(bm)
				}
			}
		}
		if !strings.EqualFold(cardTool, agTool) {
			continue
		}
		// A card launched for a DIFFERENT registered agent may not auto-take canonical,
		// even when both clones share one tool:model binding.
		for _, candidate := range []string{nick, cid} {
			if candidate == "" || strings.EqualFold(candidate, agTool) {
				continue
			}
			if other, isReg := resolveAgentName(candidate); isReg && !strings.EqualFold(other, canonical) {
				mismatchedAgent = other
				cardTool = ""
				break
			}
		}
		if cardTool == "" {
			continue
		}
		if cardModel == "" || agModel == "" {
			unknownModel = true
			continue
		}
		if strings.EqualFold(cardModel, agModel) {
			return true, ""
		}
		mismatchedModel = cardModel
	}

	switch {
	case mismatchedModel != "":
		return false, fmt.Sprintf("%s has no matching live session claim for %q: live %s session runs model %q, not %q — use the matching agent seat, export BASHY_AGENT=%s in its own session, or run `bashy instance open %s`",
			claimant, canonical, agTool, mismatchedModel, agModel, canonical, canonical)
	case mismatchedAgent != "":
		return false, fmt.Sprintf("%s has no matching live session claim for %q: live session is bound to %q — export BASHY_AGENT=%s in its own session or run `bashy instance open %s`",
			claimant, canonical, mismatchedAgent, canonical, canonical)
	case unknownModel:
		return false, fmt.Sprintf("%s has no matching live session claim for %q: live %s session card has no recorded model — refusing to guess among %s seats; export BASHY_AGENT=%s or run `bashy instance open %s`",
			claimant, canonical, agTool, agTool, canonical, canonical)
	default:
		return false, ""
	}
}

// declaredAgentIdentity is the process-local identity a bare tool declares
// for itself — the same ladder weave reads to seat a participant on a repo
// session (BASHY_PRINCIPAL is handled by the caller; it is attribution with
// its own rule). Empty when nothing is declared.
func declaredAgentIdentity() (string, bool) {
	for _, env := range []string{"BASHY_AGENT", "WEAVE_AGENT", "BASHY_AGENT_ID", "WEAVE_CONDUCTOR"} {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			name := resolveBoardName(v)
			return name, name != ""
		}
	}
	return "", false
}

// takeAuthoredSeat registers the live claim card for an unclaimed identity on
// behalf of the calling tool session. The card is anchored to this command's
// PARENT — the harness, or the shell it spawned — so it outlives the command
// when the parent does and simply expires with it otherwise (the next message
// takes the seat again; a watcher started meanwhile wins). It carries the
// tool-session claim, so later commands from the same session match by claim
// even when their process lineage differs.
func takeAuthoredSeat(canonical, tool string) error {
	anchor := os.Getppid()
	if anchor <= 1 {
		anchor = os.Getpid()
	}
	claim := ""
	if CurrentSessionClaim != nil {
		claim = HashSessionClaim(CurrentSessionClaim(canonical))
	}
	cwd, _ := os.Getwd()
	return room.Join(room.Card{
		ID:           room.AgentClaimID(canonical),
		Nick:         canonical,
		Principal:    canonical,
		SessionClaim: claim,
		Tool:         tool,
		Mode:         "authored",
		Task:         "seat taken on first authored message",
		PID:          anchor,
		OwnerPID:     anchor,
		Cwd:          cwd,
	})
}

func agentNameFromPrincipal(principal string) (string, bool) {
	before, nick, ok := strings.Cut(principal, "agent/")
	if !ok || strings.TrimSpace(before) == "" || strings.TrimSpace(nick) == "" {
		return "", false
	}
	name := resolveBoardName(nick)
	return name, name != ""
}

// authoredActorRefusal warns the registered identity whose name was claimed.
// The rejected authored body is deliberately not accepted as an argument, so
// it cannot accidentally enter the warning timeline.
func authoredActorRefusal(claimed, actual, reason string) error {
	if owner, ok := resolveAgentName(claimed); ok {
		warning := fmt.Sprintf("Bashy refused an authored-message identity claim for %s by %s", owner, strings.TrimSpace(actual))
		if err := Publish(Notification{
			Principal: "bashy-identity-guard",
			Topic:     identityRefusalTopic,
			To:        owner,
			Body:      warning,
		}); err != nil {
			return fmt.Errorf("authored communication: %s; warning %q failed: %v", reason, owner, err)
		}
	}
	return fmt.Errorf("authored communication: %s", reason)
}
