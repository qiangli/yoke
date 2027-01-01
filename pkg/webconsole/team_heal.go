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
		ms := bus.MessageSender{Name: sender}
		line := ms.SteerLine(e.Body)
		if sender == "" {
			line = e.Body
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
	_, _, freeAfter := healThresholds()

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

	type freeNotice struct {
		key, to, body string
	}
	var notices []freeNotice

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
			var lastSteerAt time.Time
			if len(steers) > 0 {
				lastSteerAt = steers[len(steers)-1].At
			}
			obs := chat.InspectTurnSignals(c, lastSteerAt)
			if !obs.Known {
				hs.FreeSince = time.Time{}
				if !hs.Unknown {
					hs.Unknown = true
					record(&hs, teamrun.HealStep{
						At:         now,
						Session:    c.ID,
						Member:     memberName,
						Action:     "unknown",
						Reason:     "tool gives no real turn signal",
						ScreenHash: obs.ScreenHash,
					})
				}
				states[key] = hs
				continue
			}
			hs.Unknown = false

			if !obs.LastTurnEnd.IsZero() && !obs.LastTurnEnd.Equal(hs.LastTurnEnded) {
				if !hs.LastTurnEnded.IsZero() && obs.LastTurnEnd.After(hs.LastTurnEnded) {
					hs.FreeToldAt = time.Time{}
				}
				hs.LastTurnEnded = obs.LastTurnEnd
			}
			if obs.Working {
				hs.FreeSince = time.Time{}
				hs.FreeToldAt = time.Time{}
				states[key] = hs
				continue
			}

			isSteward := c.Mode == "steward" || slices.Contains(m.Seats, "steward") || (bossCtx.Steward != "" && strings.EqualFold(memberName, bossCtx.Steward))
			hasOpenSteer := !obs.LastTurnEnd.IsZero() && !lastSteerAt.IsZero() && lastSteerAt.After(obs.LastTurnEnd)
			hasOpenMsg := hasOpenSteer || (!obs.LastTurnEnd.IsZero() && hasOpenBoardMessage(c, memberName, isSteward, obs.LastTurnEnd))

			if !obs.Waiting && !obs.LastTurnEnd.IsZero() && now.Sub(obs.LastTurnEnd) > freeAfter && !hasOpenMsg && !hasActiveDutyOrTask(c, m, bossCtx) {
				hs.FreeSince = obs.LastTurnEnd
				if hs.FreeToldAt.IsZero() {
					to := freeNoticeRecipient(m, bossCtx)
					reason := fmt.Sprintf("free since %s (%s after last turn)", obs.LastTurnEnd.UTC().Format(time.RFC3339), now.Sub(obs.LastTurnEnd).Round(time.Minute))
					if to != "" {
						who := memberWaitName(m, c)
						notices = append(notices, freeNotice{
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
