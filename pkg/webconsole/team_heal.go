// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
)

const teamHealTick = time.Minute

func healThresholds() (stuckAfter, escalateAfter, freeAfter time.Duration) {
	fresh, claimed := ask.StallThresholds(0, 0)
	if fresh <= 0 {
		fresh = 10 * time.Minute
	}
	if claimed <= 0 {
		claimed = 30 * time.Minute
	}
	stuckAfter = max(fresh/2, time.Millisecond)
	escalateAfter = max(fresh/5, time.Millisecond)
	freeAfter = max((2*claimed)/3, time.Millisecond)
	return stuckAfter, escalateAfter, freeAfter
}

func (s *server) watchTeamHeal(ctx context.Context, out io.Writer) {
	tick := time.NewTicker(teamHealTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if err := HealSweep(ctx, time.Now()); err != nil && out != nil {
			fmt.Fprintf(out, "team heal sweep: %v\n", err)
		}
	}
}

type typedSteerDelivery struct {
	ID     string
	At     time.Time
	Sender string
	Body   string
	Line   string
}

func parseEventTime(raw string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw)); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func collectTypedSteers(events []room.Event, c room.Card) []typedSteerDelivery {
	joined := parseEventTime(c.Joined)
	var out []typedSteerDelivery
	for _, e := range events {
		if e.Type != room.EventSteer || e.Target != c.ID || e.Body == "<Enter>" || strings.TrimSpace(e.Body) == "" {
			continue
		}
		at := parseEventTime(e.TS)
		if !joined.IsZero() && !at.IsZero() && at.Before(joined) {
			continue
		}
		sender := strings.TrimSpace(e.Actor)
		line := e.Body
		if sender != "" {
			ms := bus.MessageSender{Name: sender}
			line = ms.SteerLine(e.Body)
		}
		out = append(out, typedSteerDelivery{
			ID:     fmt.Sprintf("steer:%d:%s", e.Seq, e.TS),
			At:     at,
			Sender: sender,
			Body:   e.Body,
			Line:   line,
		})
	}
	return out
}

func openSteersSince(steers []typedSteerDelivery, lastTurnEnd time.Time) []typedSteerDelivery {
	if lastTurnEnd.IsZero() {
		return steers
	}
	var out []typedSteerDelivery
	for _, d := range steers {
		if d.At.After(lastTurnEnd) {
			out = append(out, d)
		}
	}
	return out
}

func steerCandidates(steers []typedSteerDelivery) []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, d := range steers {
		add(d.Line)
		add(d.Body)
	}
	return out
}

func hasOpenBoardMessage(c room.Card, member string, isSteward bool, after time.Time) bool {
	joined := parseEventTime(c.Joined)
	floor := joined
	if after.After(floor) {
		floor = after
	}
	addrs := []string{c.ID, member}
	if id, ok := bus.ExplicitInstanceID(c.Principal); ok && id != "" {
		addrs = append(addrs, id, "instance/"+id)
	}
	for _, cap := range c.Caps {
		if inbox, ok := strings.CutPrefix(cap, chat.SteerInboxPrefix); ok && inbox != "" {
			addrs = append(addrs, inbox)
		}
	}
	if isSteward {
		addrs = append(addrs, "steward")
	}
	seen := map[string]bool{}
	for _, addr := range addrs {
		addr = strings.TrimSpace(addr)
		if addr == "" || seen[addr] {
			continue
		}
		seen[addr] = true
		posts, _, _, err := bus.Unseen(addr, 8)
		if err != nil {
			continue
		}
		for _, p := range posts {
			if p.Broadcast() {
				continue
			}
			at := parseEventTime(p.At)
			if floor.IsZero() || at.IsZero() || at.After(floor) {
				return true
			}
		}
	}
	return false
}

func sessionTakesMessages(c room.Card, now time.Time) bool {
	if c.ID == "" || !room.LocalOwner(c) {
		return false
	}
	switch c.Mode {
	case "oneshot", "weave", "external", "shell", "peek", "authored":
		return false
	}
	if room.HasCapability(c, room.CapReplyText) || c.Turn.Active(now) {
		return false
	}
	return chat.SteerableCard(c) && strings.TrimSpace(c.CtlSock) != ""
}

func hasActiveDutyOrTask(c room.Card, m team.Member, bossCtx team.BossContext) bool {
	if strings.TrimSpace(c.Task) != "" || strings.TrimSpace(c.Todo) != "" {
		return true
	}
	if strings.TrimSpace(m.Task) != "" || strings.TrimSpace(m.Todo) != "" {
		return true
	}
	if m.State == "leased" {
		return true
	}
	if c.Mode == "steward" || slices.Contains(m.Seats, "steward") || slices.Contains(m.Seats, "assistant") {
		return true
	}
	for _, seat := range m.Seats {
		if strings.HasPrefix(seat, "conductor:") {
			return true
		}
	}
	name := strings.TrimSpace(m.Name)
	if name == "" {
		name = team.CardMember(c)
	}
	if bossCtx.Steward != "" && strings.EqualFold(name, bossCtx.Steward) {
		return true
	}
	if bossCtx.Assistant != "" && strings.EqualFold(name, bossCtx.Assistant) {
		return true
	}
	for _, mgr := range bossCtx.Managers {
		if mgr != "" && strings.EqualFold(name, mgr) {
			return true
		}
	}
	return false
}

func freeNoticeRecipient(m team.Member, bossCtx team.BossContext) string {
	boss := team.BossOf(m, bossCtx)
	if boss.IsAgent() {
		if strings.TrimSpace(boss.Member) != "" {
			return strings.TrimSpace(boss.Member)
		}
		return strings.TrimSpace(boss.Role)
	}
	if strings.TrimSpace(bossCtx.Steward) != "" && !strings.EqualFold(bossCtx.Steward, m.Name) {
		return strings.TrimSpace(bossCtx.Steward)
	}
	return ""
}

func clearStall(hs *teamrun.HealSessionState) {
	hs.StallMsgID = ""
	hs.StallMsgAt = time.Time{}
	hs.Sender = ""
	hs.EnterAt = time.Time{}
	hs.EscalatedAt = time.Time{}
}

func stuckAlertRecipients(c room.Card, m team.Member, memberName string, openSteers []typedSteerDelivery, bossCtx team.BossContext) []string {
	var out []string
	isSelf := func(target string) bool {
		t := strings.TrimSpace(target)
		return t == "" || strings.EqualFold(t, "owner") || strings.EqualFold(t, c.ID) || strings.EqualFold(t, memberName) || (c.Nick != "" && strings.EqualFold(t, c.Nick))
	}
	add := func(target string) {
		target = strings.TrimSpace(target)
		if isSelf(target) {
			return
		}
		for _, existing := range out {
			if strings.EqualFold(existing, target) {
				return
			}
		}
		out = append(out, target)
	}
	for _, d := range openSteers {
		add(d.Sender)
	}
	boss := team.BossOf(m, bossCtx)
	if boss.IsAgent() {
		if strings.TrimSpace(boss.Member) != "" {
			add(boss.Member)
		} else {
			add(boss.Role)
		}
	}
	return out
}

// HealSweep runs one pass of session auto-heal and free-agent detection at now.
func HealSweep(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	on, err := teamrun.HealEnabled()
	if err != nil || !on {
		return err
	}
	st, err := teamrun.Load()
	if err != nil || st.State != teamrun.Running {
		return err
	}
	stuckAfter, escalateAfter, freeAfter := healThresholds()

	rawCards, err := room.PeekMembers()
	if err != nil {
		return err
	}
	cards := team.PageCards(rawCards, now)
	bossCtx, members, err := team.PeekBossContext(now)
	if err != nil {
		members, _ = team.PeekMembers()
		bossCtx = team.BossContext{Members: startersByName(members)}
	}
	if name, _ := currentAssistant(); name != "" {
		bossCtx.Assistant = name
	}
	if name := currentSteward(); name != "" {
		bossCtx.Steward = name
		bossCtx.StewardRunning = true
	}
	memberBySession := map[string]team.Member{}
	for _, m := range members {
		if m.Session != "" {
			memberBySession[m.Session] = m
		}
	}
	events, _ := room.Timeline(0)

	type healNotice struct {
		key, to, body string
	}
	var notices []healNotice

	err = teamrun.UpdateHealSessions(func(states map[string]teamrun.HealSessionState) ([]teamrun.HealStep, error) {
		liveKeys := map[string]bool{}
		var steps []teamrun.HealStep

		record := func(hs *teamrun.HealSessionState, step teamrun.HealStep) {
			cp := step
			hs.LastStep = &cp
			steps = append(steps, cp)
		}

		for _, c := range cards {
			if !sessionTakesMessages(c, now) {
				continue
			}
			m, ok := memberBySession[c.ID]
			if !ok {
				m = memberForCard(c)
			}
			memberName := strings.TrimSpace(m.Name)
			if memberName == "" {
				memberName = team.CardMember(c)
			}
			if st.Held(memberName) || st.Held(c.ID) {
				continue
			}
			key := teamrun.HealSessionKey(c.ID, c.PID, c.HolderStart)
			liveKeys[key] = true

			sessOn, _, serr := teamrun.HealSessionEnabled(c.ID, memberName, true)
			if serr != nil || !sessOn {
				delete(states, key)
				continue
			}

			hs := states[key]
			hs.Session = c.ID
			hs.Member = memberName
			hs.PID = c.PID
			hs.HolderStart = c.HolderStart

			steers := collectTypedSteers(events, c)
			baseObs := chat.InspectTurnSignals(c, time.Time{})
			if !baseObs.Known {
				hs.FreeSince = time.Time{}
				clearStall(&hs)
				if !hs.Unknown {
					hs.Unknown = true
					record(&hs, teamrun.HealStep{
						At:         now,
						Session:    c.ID,
						Member:     memberName,
						Action:     "unknown",
						Reason:     "tool gives no real turn signal",
						ScreenHash: baseObs.ScreenHash,
					})
				}
				states[key] = hs
				continue
			}

			if !baseObs.LastTurnEnd.IsZero() && !baseObs.LastTurnEnd.Equal(hs.LastTurnEnded) {
				if !hs.LastTurnEnded.IsZero() && baseObs.LastTurnEnd.After(hs.LastTurnEnded) {
					hs.FreeToldAt = time.Time{}
					clearStall(&hs)
				}
				hs.LastTurnEnded = baseObs.LastTurnEnd
			}

			openSteers := openSteersSince(steers, baseObs.LastTurnEnd)
			var checkAt time.Time
			if !hs.StallMsgAt.IsZero() {
				checkAt = hs.StallMsgAt
			} else if len(openSteers) > 0 {
				checkAt = openSteers[0].At
			}
			obs := chat.InspectTurnSignals(c, checkAt)

			if obs.Working || (!checkAt.IsZero() && obs.StartedAfter) {
				hs.Unknown = false
				hs.FreeSince = time.Time{}
				hs.FreeToldAt = time.Time{}
				clearStall(&hs)
				states[key] = hs
				continue
			}

			// Case B: a question or dialog waits on screen for the person — do nothing.
			// Note: an unrecognized looksLikeQuestionForm menu with an overdue steer is
			// handled below in A so it records "unknown" without pressing Enter.
			if len(openSteers) == 0 && obs.Waiting {
				hs.Unknown = false
				hs.FreeSince = time.Time{}
				states[key] = hs
				continue
			}

			// Case A: typed EventSteer deliveries older than stuckAfter with no turn started.
			if len(openSteers) > 0 {
				hs.FreeSince = time.Time{}
				if !chat.AutoEnterAllowed(c) {
					clearStall(&hs)
					states[key] = hs
					continue
				}
				first := openSteers[0]
				if hs.StallMsgID == "" {
					hs.StallMsgID = first.ID
					hs.StallMsgAt = first.At
					hs.Sender = first.Sender
				}
				// Recognized ParseWait / VisibleDialogGate question for the person -> Case B, do nothing.
				if obs.Waiting && !hs.EnterAt.IsZero() {
					states[key] = hs
					continue
				}
				if !hs.StallMsgAt.IsZero() && now.Sub(hs.StallMsgAt) > stuckAfter {
					if hs.EnterAt.IsZero() {
						// Recognized wait/gate for the person (Case B): leave untouched, not unknown.
						if isRecognizedPersonWait(c) {
							hs.Unknown = false
							states[key] = hs
							continue
						}
						hash, sent, unknownWhy, _ := chat.SteerVerifiedEnterSystem(c, steerCandidates(openSteers))
						if sent {
							hs.Unknown = false
							hs.EnterAt = now
							record(&hs, teamrun.HealStep{
								At:         now,
								Session:    c.ID,
								Member:     memberName,
								Action:     "enter",
								Reason:     fmt.Sprintf("open delivery %s older than %s with unsent text in composer", hs.StallMsgID, stuckAfter),
								MsgID:      hs.StallMsgID,
								ScreenHash: hash,
							})
						} else if unknownWhy != "" {
							hs.Unknown = true
							if hs.LastStep == nil || hs.LastStep.Action != "unknown" || hs.LastStep.MsgID != hs.StallMsgID || hs.LastStep.Reason != unknownWhy {
								record(&hs, teamrun.HealStep{
									At:         now,
									Session:    c.ID,
									Member:     memberName,
									Action:     "unknown",
									Reason:     unknownWhy,
									MsgID:      hs.StallMsgID,
									ScreenHash: hash,
								})
							}
						}
					} else if hs.EscalatedAt.IsZero() && now.Sub(hs.EnterAt) >= escalateAfter {
						hs.EscalatedAt = now
						who := memberWaitName(m, c)
						for _, to := range stuckAlertRecipients(c, m, memberName, openSteers, bossCtx) {
							notices = append(notices, healNotice{
								key:  fmt.Sprintf("heal-stuck:%s:%s:%s:%s", c.ID, c.HolderStart, hs.StallMsgID, strings.ToLower(to)),
								to:   to,
								body: fmt.Sprintf("%s (%s) has not started a turn %s after Enter for an open message; check Needs you to restart when ready.", who, c.ID, escalateAfter),
							})
						}
						record(&hs, teamrun.HealStep{
							At:         now,
							Session:    c.ID,
							Member:     memberName,
							Action:     "escalate",
							Reason:     fmt.Sprintf("no turn %s after Enter for %s; notified sender/manager and Needs you", escalateAfter, hs.StallMsgID),
							MsgID:      hs.StallMsgID,
							ScreenHash: obs.ScreenHash,
						})
					}
				}
				states[key] = hs
				continue
			}

			hs.Unknown = false
			clearStall(&hs)

			// Case C: last turn ended > freeAfter ago, no open message (steer or board), no task.
			isSteward := c.Mode == "steward" || slices.Contains(m.Seats, "steward") || (bossCtx.Steward != "" && strings.EqualFold(memberName, bossCtx.Steward))
			hasOpenMsg := !obs.LastTurnEnd.IsZero() && hasOpenBoardMessage(c, memberName, isSteward, obs.LastTurnEnd)

			if !obs.Waiting && !obs.LastTurnEnd.IsZero() && now.Sub(obs.LastTurnEnd) > freeAfter && !hasOpenMsg && !hasActiveDutyOrTask(c, m, bossCtx) {
				hs.FreeSince = obs.LastTurnEnd
				if hs.FreeToldAt.IsZero() {
					to := freeNoticeRecipient(m, bossCtx)
					reason := fmt.Sprintf("free since %s (%s after last turn)", obs.LastTurnEnd.UTC().Format(time.RFC3339), now.Sub(obs.LastTurnEnd).Round(time.Minute))
					if to != "" {
						who := memberWaitName(m, c)
						notices = append(notices, healNotice{
							key:  fmt.Sprintf("heal-free:%s:%s:%d", c.ID, c.HolderStart, obs.LastTurnEnd.UnixNano()),
							to:   to,
							body: fmt.Sprintf("%s (%s) is free since %s with no open message and no task.", who, c.ID, obs.LastTurnEnd.UTC().Format(time.RFC3339)),
						})
					}
					hs.FreeToldAt = now
					record(&hs, teamrun.HealStep{
						At:         now,
						Session:    c.ID,
						Member:     memberName,
						Action:     "free",
						Reason:     reason,
						ScreenHash: obs.ScreenHash,
					})
				}
			} else {
				hs.FreeSince = time.Time{}
			}
			states[key] = hs
		}

		for k := range states {
			if !liveKeys[k] {
				delete(states, k)
			}
		}
		return steps, nil
	})
	if err != nil {
		return err
	}

	for _, n := range notices {
		_, _ = bus.PostMessageOnce(ctx, n.key, bus.Post{From: "bashy", To: n.to, Body: n.body})
	}
	return nil
}

func isRecognizedPersonWait(c room.Card) bool {
	screen, _, ok := chat.ReadCardScreen(c)
	if !ok {
		return false
	}
	if agentpty.VisibleDialogGate(screen).Kind != agentpty.GateNone {
		return true
	}
	_, waiting := agentpty.ParseWait(screen)
	return waiting
}
