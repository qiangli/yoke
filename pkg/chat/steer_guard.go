package chat

import (
	"fmt"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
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
