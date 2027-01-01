package meet

import (
	"context"
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

var todayInterrupt = chat.InterruptAsPerson
var briefSteer = chat.QueueAsPerson

// An instance is an exact launch, never a program name. A named holder
// can be started only when no interactive candidate exists.
func assistantTarget(out []TodaySeat, cards []room.Card, holder string) {
	s := &out[0]
	s.holder = holder
	s.Live = false
	if holder == "" {
		return
	}
	instance, _ := bus.ExplicitInstanceID(holder)
	var eligible []room.Card
	members := map[string]bool{}
	for _, seat := range out {
		if seat.ID == "member:"+holder && seat.card.ID != "" {
			members[seat.card.ID] = true
		}
	}
	for _, c := range cards {
		if strings.HasPrefix(c.ID, "instance:") {
			// A named session can have both a claim and a terminal.
			if instance == "" {
				continue
			}
			if c.ID == "instance:"+instance && c.Mode == "oneshot" {
				return
			}
		}
		switch c.Mode {
		case "oneshot", "peek", "shell":
			continue
		}
		if instance != "" {
			eligible = append(eligible, c)
			continue
		}
		// A session ID or display name can coincide with a different member.
		// Fall back to these labels only on cards without member identity.
		if fleet.SameMember(c.Member, holder) || members[c.ID] || c.Member == "" && (c.ID == holder || fleet.SameMember(c.Nick, holder)) {
			eligible = append(eligible, c)
		}
	}
	if instance != "" {
		s.card, _ = team.SeatSession(holder, instance, eligible)
	} else if len(eligible) == 1 {
		s.card = eligible[0]
	} else if len(eligible) == 0 {
		s.launchable = true
	} else {
		var names []string
		for _, c := range eligible {
			name := c.ID
			if opaqueWindow.MatchString(name) {
				name = windowNick(c) + " (" + windowKey(c)[:6] + ")"
			}
			names = append(names, name)
		}
		s.unavailable = fmt.Sprintf("Your assistant is open in %d windows (%s). Close the extra windows and try again.", len(names), strings.Join(names, ", "))
	}
	if s.card.PID <= 0 || s.card.HolderStart == "" || !chat.SteerableCard(s.card) {
		s.card = room.Card{}
	}
	s.Live = s.card.ID != ""
}

type AssistantLauncher func(context.Context, string) (string, error)

// TodaySendWithLauncher is for the local owner's console. The launcher
// receives only the stored member name, never text or a browser address.
func TodaySendWithLauncher(ctx context.Context, human, seat, id, text string, launch AssistantLauncher) (TodayReceipt, error) {
	return sendTodayMail(ctx, human, seat, id, text, launch, false)
}

func pendingAnswer(ref *TodayRef, status string, s TodaySeat) bool {
	return ref != nil && ref.Seat == "assistant" && ref.AssistantWindow != "" &&
		ref.AssistantWindow == s.SessionKey && ref.AgentKey == s.AgentKey && s.CanReceiveNow() &&
		(status == "sent" || status == "waiting" || status == "delivered")
}

// StopAssistantAnswer interrupts only the latest pending request in this window.
func StopAssistantAnswer(human, id, window string) error {
	dm, err := ensureRelayDM("assistant", human)
	if err != nil {
		return err
	}
	unlock, err := todayLock(dm)
	if err != nil {
		return err
	}
	defer unlock()
	events, err := relayDMRoomEvents(dm.room, false)
	if err != nil {
		return err
	}
	seats, err := TodaySeats()
	if err != nil {
		return err
	}
	s := seats[0]
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if e.Role != "user" || e.Today == nil || e.Today.Seat != "assistant" {
			continue
		}
		if s.card.CtlSock == "" || !pendingAnswer(e.Today, e.Status, s) || e.Today.ID != id || s.SessionKey != window {
			return ErrTodaySeat
		}
		if err := todayInterrupt(s.card, "owner"); err != nil {
			return err
		}
		return AppendEvent(dm.room.ID, Event{Kind: "today-status", Speaker: "Brief", TS: nowFn(), Status: "stopped", Today: e.Today})
	}
	return ErrTodaySeat
}

// AssistantUnavailable contains only a display-safe reason, never a launcher error.
type AssistantUnavailable string

func (e AssistantUnavailable) Error() string { return string(e) }
func (e AssistantUnavailable) Unwrap() error { return ErrTodaySeat }
func (s TodaySeat) assistantError(liveOnly bool) error {
	if s.unavailable != "" {
		return AssistantUnavailable(s.unavailable)
	}
	if s.Stopped != "" {
		return AssistantUnavailable("Your assistant is stopped. Resume it on your computer first.")
	}
	if s.holder == "" {
		return AssistantUnavailable("No assistant is assigned. Choose one on Team.")
	}
	if liveOnly {
		return AssistantUnavailable("Your assistant is not running. Start it on your computer first.")
	}
	return AssistantUnavailable("Your assistant is not running and could not be started. Check Team and try again.")
}
