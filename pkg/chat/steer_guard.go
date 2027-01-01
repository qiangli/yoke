package chat

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
)

// Steering follows the chain (chain-of-command contract). The check runs where
// a frame reaches a control socket, so no command can forget it. Mail is never
// a steer and is not checked here.

// Seams for tests.
var (
	proveCaller = bus.ProveCaller
	seatAbove   = func(caller, target []string) (bool, error) { return team.Above(caller, target, time.Now()) }
	leaseHolder = agentpool.HoldsLease
	// steerSystemSend is for the system's own senders, reached only through
	// SteerSystem, SteerAsPerson and a session's own steer queue.
	steerSystemSend = agentpty.SendSystemFrame
)

var (
	healOpenedByPerson     = bus.OpenedByPerson
	steerVerifyEnterDelay  = 300 * time.Millisecond
	beforeVerifiedEnterKey func(room.Card)
)

func init() { agentpty.Guard = guardSocket }

// MaySteer asks for a command that saves its line before typing it.
func MaySteer(target room.Card) error { return guardSteer(target) }

func guardSocket(sock string) error {
	cards, err := room.PeekMembers()
	if err != nil {
		return fmt.Errorf("chat: steer refused: cannot read the live sessions: %w; check them with bashy chat sessions", err)
	}
	for _, c := range cards {
		if c.CtlSock == sock {
			return guardSteer(c)
		}
	}
	return guardSteer(room.Card{CtlSock: sock})
}

// guardSteer decides one steer and records the decision, never the text.
func guardSteer(target room.Card) error {
	caller, err := proveCaller()
	reason := ""
	if err == nil {
		reason, err = maySteer(caller, target)
	}
	actor, id := caller.String(), target.ID
	if actor == "" {
		actor = "unproven"
	}
	if id == "" {
		id = "unknown session"
	}
	if err != nil {
		_ = room.Emit(room.Event{Type: room.EventSteerCheck, Actor: actor, Target: id, Body: "refused: " + err.Error()})
		return fmt.Errorf("chat: steer of %s refused: %w; send it as mail with bashy mb send %s TEXT, or ask your manager to steer it", id, err, id)
	}
	_ = room.Emit(room.Event{Type: room.EventSteerCheck, Actor: actor, Target: id, Body: "allowed: " + reason})
	return nil
}

func maySteer(caller bus.ProvenCaller, target room.Card) (string, error) {
	if caller.Person {
		return "person", nil
	}
	if target.ID == "" {
		return "", fmt.Errorf("no launch record names the session")
	}
	names := bus.CardNames(target)
	if caller.Session != "" {
		for _, n := range names {
			for _, own := range caller.Names {
				if strings.EqualFold(n, own) {
					return "", fmt.Errorf("a session does not steer itself")
				}
			}
			if strings.EqualFold(n, caller.Session) {
				return "", fmt.Errorf("a session does not steer itself")
			}
		}
		if target.LaunchedBy == caller.Session && caller.Start != "" && target.LaunchStart == caller.Start {
			return "launched it", nil
		}
		if leaseHolder(target.ID, caller.Session, caller.Start) {
			return "lease", nil
		}
	}
	above, err := seatAbove(append([]string{caller.Session}, caller.Names...), names)
	if err != nil {
		return "", fmt.Errorf("cannot read the chain: %w", err)
	}
	if !above && caller.Session != "" && role.SprintSeats != nil {
		seats, e := role.SprintSeats(time.Now())
		if e != nil {
			return "", fmt.Errorf("cannot read sprint seats: %w. Check bashy sprint board", e)
		}
		for _, s := range seats {
			if reviewerMaySteer(s, caller, target) {
				return "handoff reviewer", nil
			}
		}
	}
	if !above {
		return "", fmt.Errorf("%s holds no seat above it, no lease on it and did not launch it", caller)
	}
	return "seat above", nil
}

// SteerSystem steers for the system itself: a steward duty, a recorded
// handoff, an answered request. It is reached from inside the process only.
func SteerSystem(id, from, text string) (SteerReceipt, error) {
	c, err := findMember(id)
	if err != nil {
		return SteerReceipt{}, err
	}
	return steerSession(c, from, text, steerSystemSend, nil)
}

// SteerAsPerson steers for the signed-in person: at the console, whose session
// and origin the caller has checked, or as the remote owner of a run, whose
// relation and approval it has checked.
func SteerAsPerson(c room.Card, from, text string) (SteerReceipt, error) {
	return steerSession(c, from, text, steerSystemSend, nil)
}

// InterruptAsPerson is InterruptSession for the same caller.
func InterruptAsPerson(c room.Card, from string) error {
	return interruptSession(c, from, steerSystemSend)
}

func reviewerMaySteer(s role.SprintSeat, c bus.ProvenCaller, target room.Card) bool {
	if !s.Open || s.Ended || s.Reviewer == "" || s.Liveness != role.LivenessLive || s.Holder == "" || s.Assigned != s.Holder || c.Session == "" || c.Start == "" || s.ReviewerSession != c.Session || s.ReviewerStart != c.Start {
		return false
	}
	if s.HolderInstance != "" {
		return target.Instance == s.HolderInstance
	}
	return target.ID == s.Holder
}

// QueueAsPerson uses the same prompt check and transport as SteerAsPerson.
// Brief tracks replies through owner mail, so it need not wait for a turn.
func QueueAsPerson(c room.Card, from, text string) (SteerReceipt, error) {
	if err := checkSessionPrompt(c); err != nil {
		return SteerReceipt{}, err
	}
	return steerCard(c, from, text, steerSystemSend, nil)
}

// AutoEnterAllowed reports whether automatic lost-Enter recovery is enabled for c.
// Terminals attended directly by a person default to off unless explicitly enabled
// for that session in team/settings.json.
func AutoEnterAllowed(c room.Card) bool {
	defaultOn := !(c.Mode == "interactive" && !strings.HasPrefix(c.ID, "pool-") && healOpenedByPerson(c))
	on, _, err := teamrun.HealSessionEnabled(c.ID, team.CardMember(c), defaultOn)
	return err == nil && on
}

// SteerVerifiedEnterSystem sends one conditional Enter only when ALL hold:
//   - c is not turn-blocked;
//   - no recognized gate, ParseWait prompt, or looksLikeQuestionForm menu is on screen;
//   - the composer input line visibly holds one of the unsent deliveries bashy typed;
//   - the screen hash is unchanged right before sending;
//   - the PTY typing hold reports nobody is typing.
//
// When positive evidence is absent (unknown menu, empty or different composer,
// unreadable screen, or typing/changed screen), sent is false, no key is sent,
// and unknownReason explains why.
func SteerVerifiedEnterSystem(c room.Card, deliveries []string) (screenHash string, sent bool, unknownReason string, err error) {
	return steerVerifiedEnterWith(c, deliveries, steerSystemSend)
}

func steerVerifiedEnterWith(c room.Card, deliveries []string, send func(string, string) error) (screenHash string, sent bool, unknownReason string, err error) {
	if err := checkTurn(c); err != nil {
		return "", false, "", err
	}
	if strings.TrimSpace(c.CtlSock) == "" {
		return "", false, "no control socket", nil
	}
	screen1, hash1, ok := ReadCardScreen(c)
	if !ok {
		return "", false, "screen unreadable or empty", nil
	}
	if v := visibleCardGate(c); v.Kind != agentpty.GateNone {
		return hash1, false, "dialog gate visible on screen", nil
	}
	if agentpty.VisibleDialogGate(screen1).Kind != agentpty.GateNone {
		return hash1, false, "dialog gate visible on screen", nil
	}
	if _, waiting := agentpty.ParseWait(screen1); waiting {
		return hash1, false, "question waiting on screen", nil
	}
	if agentpty.LooksLikeQuestionForm(screen1) {
		return hash1, false, "unrecognized menu or selection form on screen", nil
	}
	if _, holds := agentpty.ComposerHoldsUnsent(screen1, deliveries); !holds {
		return hash1, false, "composer does not hold the unsent delivery", nil
	}
	if beforeVerifiedEnterKey != nil {
		beforeVerifiedEnterKey(c)
	}
	screen2, hash2, ok2 := ReadCardScreen(c)
	if !ok2 || hash2 != hash1 {
		return hash2, false, "screen changed before Enter", nil
	}
	if agentpty.VisibleDialogGate(screen2).Kind != agentpty.GateNone || agentpty.LooksLikeQuestionForm(screen2) {
		return hash2, false, "screen changed to a dialog or form before Enter", nil
	}
	if _, waiting := agentpty.ParseWait(screen2); waiting {
		return hash2, false, "screen changed to a question before Enter", nil
	}
	if _, holds := agentpty.ComposerHoldsUnsent(screen2, deliveries); !holds {
		return hash2, false, "composer changed before Enter", nil
	}
	if err := send(c.CtlSock, agentpty.VerifiedEnterFrame(hash1, deliveries...)); err != nil {
		if errors.Is(err, agentpty.ErrHeldTyping) || errors.Is(err, agentpty.ErrEnterUnverified) {
			return hash1, false, err.Error(), nil
		}
		return hash1, false, "", err
	}
	_ = room.Emit(room.Event{Type: room.EventSteer, Actor: "bashy", Target: c.ID, Body: "<Enter>"})
	return hash1, true, "", nil
}

// verifySteerEnterAtSource checks shortly after chat steer typed a line whether
// that exact line still sits unsent in the composer, and if so sends one verified Enter.
func verifySteerEnterAtSource(c room.Card, typedLine string, send func(string, string) error) bool {
	if strings.TrimSpace(typedLine) == "" || strings.TrimSpace(c.LogPath) == "" || !AutoEnterAllowed(c) {
		return false
	}
	if steerVerifyEnterDelay > 0 {
		time.Sleep(steerVerifyEnterDelay)
	}
	hash, sent, _, err := steerVerifiedEnterWith(c, []string{typedLine}, send)
	if err == nil && sent {
		_ = teamrun.RecordHealStep(teamrun.HealStep{
			At:         time.Now().UTC(),
			Session:    c.ID,
			Member:     team.CardMember(c),
			Action:     "enter",
			Reason:     "unsent steer remained in composer after delivery",
			ScreenHash: hash,
		})
		return true
	}
	return false
}
