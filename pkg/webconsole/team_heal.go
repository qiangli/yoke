// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/steward"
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
	if c.Mode == "steward" || strings.EqualFold(m.Role, "supervisor") || strings.EqualFold(c.Role, "supervisor") ||
		slices.Contains(m.Seats, "steward") || slices.Contains(m.Seats, "assistant") || slices.Contains(m.Seats, "supervisor") {
		return true
	}
	for _, seat := range m.Seats {
		if strings.HasPrefix(seat, "conductor:") || strings.HasPrefix(seat, "deputy:") {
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
	hs.EscalatedTo = ""
	hs.EscalatedRole = ""
	hs.EscalatedSession = ""
	hs.BossAnswered = false
	hs.Notified = nil
	hs.OwnerEscalatedAt = time.Time{}
}

type chainEscalationTarget struct {
	Role    string
	Member  string
	Session string
}

func lookupMemberCI(byName map[string]team.Member, name string) (team.Member, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return team.Member{}, false
	}
	if m, ok := byName[name]; ok {
		return m, true
	}
	for k, m := range byName {
		if strings.EqualFold(k, name) || strings.EqualFold(m.Name, name) || (m.Session != "" && strings.EqualFold(m.Session, name)) {
			return m, true
		}
	}
	return team.Member{}, false
}

func sprintSupervisorsAndReviewers(cards []room.Card, members []team.Member, bossCtx team.BossContext, now time.Time) (map[int64]team.Boss, map[string]bool) {
	sprints := map[int64]string{}
	reviewers := map[string]bool{}
	markRev := func(names ...string) {
		for _, n := range names {
			n = strings.ToLower(strings.TrimSpace(n))
			if n != "" && !strings.EqualFold(n, bossCtx.Steward) && !strings.EqualFold(n, bossCtx.Assistant) {
				reviewers[n] = true
			}
		}
	}
	if role.SprintSeats != nil {
		if seats, err := role.SprintSeats(now); err == nil {
			for _, s := range seats {
				if s.Number > 0 {
					sprints[s.Number] = s.Epic
				}
				if s.Open && !s.Ended && !strings.EqualFold(s.Reviewer, s.Holder) {
					markRev(s.Reviewer, s.ReviewerSession)
				}
			}
		}
	}
	isRev := func(r string, seats []string) bool {
		return strings.EqualFold(strings.TrimSpace(r), "reviewer") || slices.ContainsFunc(seats, func(s string) bool {
			s = strings.ToLower(strings.TrimSpace(s))
			return s == "reviewer" || strings.HasPrefix(s, "reviewer:")
		})
	}
	holderOf := func(seat string) string {
		for _, m := range members {
			if slices.ContainsFunc(m.Seats, func(s string) bool { return strings.EqualFold(strings.TrimSpace(s), seat) }) {
				return m.Name
			}
		}
		return ""
	}
	for sp := range bossCtx.Managers {
		if sp > 0 {
			sprints[sp] = sprints[sp]
		}
	}
	for _, m := range members {
		if isRev(m.Role, m.Seats) {
			markRev(m.Name, m.Session)
		}
		if sp := cmp.Or(m.Sprint, m.LeaseSprint); sp > 0 {
			sprints[sp] = sprints[sp]
		}
	}
	for _, c := range cards {
		if isRev(c.Role, nil) {
			markRev(c.ID, c.Member, team.CardMember(c))
		}
		if c.Sprint > 0 {
			sprints[c.Sprint] = sprints[c.Sprint]
		}
	}

	sups := map[int64]team.Boss{}
	setSup := func(sp int64, roleLabel, member string) {
		roleLabel, member = strings.TrimSpace(roleLabel), strings.TrimSpace(member)
		if sp <= 0 || (roleLabel == "" && member == "") || reviewers[strings.ToLower(member)] || strings.EqualFold(member, bossCtx.Managers[sp]) {
			return
		}
		if sups[sp].Role == "" && sups[sp].Member == "" {
			sups[sp] = team.Boss{Kind: "supervisor", Role: roleLabel, Member: member}
		}
	}
	for _, m := range members {
		for _, seat := range m.Seats {
			if nStr, ok := strings.CutPrefix(seat, "conductor:"); ok {
				if n, _ := strconv.ParseInt(nStr, 10, 64); n > 0 {
					p := strings.ToLower(strings.TrimSpace(m.ReportsTo))
					if p != "" && p != "steward" && p != "assistant" && p != "owner" && !strings.HasPrefix(p, "reviewer") {
						setSup(n, p, holderOf(p))
					}
				}
			}
		}
		if sp := cmp.Or(m.Sprint, m.LeaseSprint); sp > 0 && (strings.EqualFold(strings.TrimSpace(m.Role), "supervisor") ||
			slices.Contains(m.Seats, fmt.Sprintf("supervisor:%d", sp)) || slices.Contains(m.Seats, fmt.Sprintf("deputy:%d", sp))) {
			setSup(sp, "supervisor", m.Name)
		}
	}
	for _, c := range cards {
		if c.Sprint > 0 && strings.EqualFold(strings.TrimSpace(c.Role), "supervisor") {
			setSup(c.Sprint, "supervisor", cmp.Or(strings.TrimSpace(team.CardMember(c)), c.ID))
		}
	}
	_, _, deputies := steward.HostSeats(now)
	for sp, epic := range sprints {
		for _, dep := range deputies {
			if !dep.Vacant && dep.Scope.CoversSprint(sp, epic) {
				addr := strings.ToLower(strings.TrimSpace(dep.Address))
				setSup(sp, addr, cmp.Or(holderOf(addr), strings.TrimSpace(dep.Holder)))
			}
		}
	}
	return sups, reviewers
}

// healEscalationLadder builds the heal-only escalation chain without altering team.BossOf:
// BossOf(worker) -> sprint manager -> sprint's own recorded supervisor -> steward -> assistant -> owner.
// A reviewer is never a superior.
func healEscalationLadder(c room.Card, m team.Member, memberName string, bossCtx team.BossContext, sups map[int64]team.Boss, reviewers map[string]bool) []team.Boss {
	same := func(a, b string) bool { return a != "" && b != "" && strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }
	isSelf := func(name string) bool { return same(name, memberName) || same(name, c.ID) }
	if slices.Contains(m.Seats, "assistant") || isSelf(bossCtx.Assistant) {
		return nil
	}
	var out []team.Boss
	add := func(roleLabel, member string) {
		roleLabel, member = strings.TrimSpace(roleLabel), strings.TrimSpace(member)
		if (roleLabel == "" && member == "") || roleLabel == "owner" || isSelf(member) ||
			strings.HasPrefix(strings.ToLower(roleLabel), "reviewer") || reviewers[strings.ToLower(member)] {
			return
		}
		for _, p := range out {
			if (member != "" && same(p.Member, member)) || (member == "" && p.Member == "" && same(p.Role, roleLabel)) {
				return
			}
		}
		out = append(out, team.Boss{Role: cmp.Or(roleLabel, "member:"+member), Member: member})
	}
	if !(c.Mode == "steward" || slices.Contains(m.Seats, "steward") || isSelf(bossCtx.Steward)) {
		sp := cmp.Or(m.Sprint, c.Sprint)
		isSup := strings.EqualFold(strings.TrimSpace(m.Role), "supervisor") || strings.EqualFold(strings.TrimSpace(c.Role), "supervisor") ||
			slices.ContainsFunc(m.Seats, func(s string) bool { return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "deputy:") }) ||
			(sp > 0 && isSelf(sups[sp].Member))
		isMgr := sp > 0 && (slices.Contains(m.Seats, fmt.Sprintf("conductor:%d", sp)) || isSelf(bossCtx.Managers[sp]))
		if !isSup && !isMgr {
			cur := m
			for range 4 {
				b := team.BossOf(cur, bossCtx)
				if !b.IsAgent() || b.Role == "steward" || b.Role == "assistant" {
					break
				}
				add(b.Role, b.Member)
				if sp == 0 {
					if nStr, ok := strings.CutPrefix(b.Role, "conductor:"); ok {
						sp, _ = strconv.ParseInt(nStr, 10, 64)
					} else if fm, ok := lookupMemberCI(bossCtx.Members, b.Member); ok && fm.Sprint > 0 {
						sp = fm.Sprint
					}
				}
				if sp > 0 || b.Member == "" {
					break
				}
				fm, ok := lookupMemberCI(bossCtx.Members, b.Member)
				if !ok || same(fm.Name, cur.Name) {
					break
				}
				cur = fm
			}
			if sp > 0 {
				add(fmt.Sprintf("conductor:%d", sp), bossCtx.Managers[sp])
			}
		}
		if sp > 0 && !isSup {
			if sup, ok := sups[sp]; ok {
				add(sup.Role, sup.Member)
			}
		}
		add("steward", bossCtx.Steward)
	}
	add("assistant", bossCtx.Assistant)
	return out
}

func findLiveBossSession(boss team.Boss, cards []room.Card, memberBySession map[string]team.Member, st teamrun.State, now time.Time) (room.Card, string, bool) {
	target := strings.TrimSpace(boss.Member)
	for _, c := range cards {
		if c.ID == "" || !room.LocalOwner(c) || c.Turn.Active(now) {
			continue
		}
		switch c.Mode {
		case "oneshot", "external", "shell", "peek", "authored":
			continue
		}
		bm, ok := memberBySession[c.ID]
		if !ok {
			bm = memberForCard(c)
		}
		cardMember := cmp.Or(strings.TrimSpace(bm.Name), team.CardMember(c))
		if st.Held(c.ID) || (cardMember != "" && st.Held(cardMember)) {
			continue
		}
		matched := false
		if target != "" {
			matched = strings.EqualFold(c.ID, target) || strings.EqualFold(c.Member, target) ||
				strings.EqualFold(cardMember, target) || (c.Nick != "" && strings.EqualFold(c.Nick, target))
		} else if boss.Role == "steward" && c.Mode == "steward" {
			matched = true
		}
		if matched {
			return c, cmp.Or(cardMember, target, c.ID), true
		}
	}
	return room.Card{}, "", false
}

func nextChainEscalationHop(c room.Card, m team.Member, memberName string, notified []teamrun.HealEscalationHop, cards []room.Card, memberBySession map[string]team.Member, bossCtx team.BossContext, sups map[int64]team.Boss, reviewers map[string]bool, st teamrun.State, now time.Time) (chainEscalationTarget, bool) {
	same := func(a, b string) bool { return a != "" && b != "" && strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }
	already := func(candMember, candSess string) bool {
		if same(candSess, c.ID) || same(candMember, c.ID) || same(candMember, memberName) || same(candSess, memberName) {
			return true
		}
		for _, h := range notified {
			if same(candMember, h.Member) || same(candSess, h.Session) || same(candMember, h.Session) || same(candSess, h.Member) {
				return true
			}
		}
		return false
	}
	for _, step := range healEscalationLadder(c, m, memberName, bossCtx, sups, reviewers) {
		bc, recipient, live := findLiveBossSession(step, cards, memberBySession, st, now)
		if live && !already(recipient, bc.ID) {
			return chainEscalationTarget{Role: step.Role, Member: recipient, Session: bc.ID}, true
		}
	}
	return chainEscalationTarget{}, false
}

func notifiedBossSpoke(hs teamrun.HealSessionState, cards []room.Card) bool {
	if hs.EscalatedAt.IsZero() || (hs.EscalatedSession == "" && hs.EscalatedTo == "") {
		return false
	}
	for _, bc := range cards {
		if (hs.EscalatedSession != "" && strings.EqualFold(bc.ID, hs.EscalatedSession)) ||
			(hs.EscalatedTo != "" && (strings.EqualFold(bc.ID, hs.EscalatedTo) || strings.EqualFold(bc.Member, hs.EscalatedTo) || strings.EqualFold(team.CardMember(bc), hs.EscalatedTo))) {
			bObs := chat.InspectTurnSignals(bc, hs.EscalatedAt)
			if bObs.Working || bObs.StartedAfter {
				return true
			}
		}
	}
	return false
}

func formatChainEscalationNotice(c room.Card, m team.Member, memberName string, hs teamrun.HealSessionState, obs chat.TurnObservation, prevHops []teamrun.HealEscalationHop, now time.Time) string {
	who := memberWaitName(m, c)
	sprintPart := ""
	if sp := cmp.Or(m.Sprint, c.Sprint); sp > 0 {
		sprintPart = fmt.Sprintf(", sprint #%d", sp)
	}
	senderNote := "open typed delivery"
	if s := strings.TrimSpace(hs.Sender); s != "" {
		senderNote = fmt.Sprintf("open typed delivery from %s", s)
	}
	if !hs.StallMsgAt.IsZero() {
		senderNote += fmt.Sprintf(" since %s", hs.StallMsgAt.UTC().Format(time.RFC3339))
	}
	screenNote := "screen: idle"
	switch {
	case obs.HasComposer && obs.ComposerText == "":
		screenNote = "screen: composer idle"
	case obs.HasComposer && obs.ComposerText != "":
		screenNote = "screen: unsent composer text remains"
	}
	priorNote := ""
	if len(prevHops) > 0 {
		prev := prevHops[len(prevHops)-1]
		label := strings.TrimSpace(prev.Role)
		if prev.Member != "" && !strings.EqualFold(prev.Member, label) {
			if label != "" {
				label = fmt.Sprintf("%s (%s)", label, prev.Member)
			} else {
				label = prev.Member
			}
		}
		priorNote = fmt.Sprintf("; %s was told at %s and also stayed silent", label, prev.At.UTC().Format(time.RFC3339))
	}
	restartTarget := cmp.Or(strings.TrimSpace(memberName), c.ID)
	restartCmd := fmt.Sprintf("or restart with: bashy team restart %s", restartTarget)
	if m.State == "leased" && m.Bench {
		restartCmd = fmt.Sprintf("or stop lease with: bashy team stop %s", restartTarget)
	}
	return fmt.Sprintf("%s (%s%s) has no turn %s after automatic Enter at %s for %s (%s)%s. Resume with: bashy chat steer %s \"continue\" (%s).",
		who, c.ID, sprintPart,
		now.Sub(hs.EnterAt).Round(time.Second), hs.EnterAt.UTC().Format(time.RFC3339),
		senderNote, screenNote, priorNote,
		c.ID, restartCmd,
	)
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
	if bossCtx.Members == nil {
		bossCtx.Members = map[string]team.Member{}
	}
	for _, c := range cards {
		m, ok := memberBySession[c.ID]
		if !ok {
			m = memberForCard(c)
		} else {
			if m.Sprint == 0 && c.Sprint > 0 {
				m.Sprint = c.Sprint
			}
			if m.Starter == "" && c.LaunchedBy != "" {
				m.Starter = c.LaunchedBy
			}
		}
		if m.Role == "" && c.Role != "" {
			m.Role = c.Role
		}
		memberBySession[c.ID] = m
		if m.Name != "" {
			if cur, exists := bossCtx.Members[m.Name]; !exists || (!cur.Working() && m.Working()) || (cur.Sprint == 0 && m.Sprint > 0) {
				if len(cur.Seats) > 0 && len(m.Seats) == 0 {
					m.Seats = cur.Seats
				}
				if cur.Role != "" && m.Role == "" {
					m.Role = cur.Role
				}
				bossCtx.Members[m.Name] = m
			}
		}
	}
	sups, reviewers := sprintSupervisorsAndReviewers(cards, members, bossCtx, now)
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
					} else if hs.OwnerEscalatedAt.IsZero() {
						if !hs.BossAnswered && notifiedBossSpoke(hs, cards) {
							hs.BossAnswered = true
						}
						if !hs.BossAnswered {
							due := hs.EscalatedAt.IsZero() && now.Sub(hs.EnterAt) >= escalateAfter ||
								!hs.EscalatedAt.IsZero() && now.Sub(hs.EscalatedAt) >= escalateAfter
							if due {
								prevHops := slices.Clone(hs.Notified)
								target, hasNext := nextChainEscalationHop(c, m, memberName, hs.Notified, cards, memberBySession, bossCtx, sups, reviewers, st, now)
								if hasNext {
									hs.EscalatedAt = now
									hs.EscalatedTo = target.Member
									hs.EscalatedRole = target.Role
									hs.EscalatedSession = target.Session
									hs.BossAnswered = false
									hs.Notified = append(hs.Notified, teamrun.HealEscalationHop{
										Role:    target.Role,
										Member:  target.Member,
										Session: target.Session,
										At:      now,
									})
									notices = append(notices, healNotice{
										key:  fmt.Sprintf("heal-stuck:%s:%s:%s:%s:%s", c.ID, c.HolderStart, hs.StallMsgID, strings.ToLower(target.Role), strings.ToLower(target.Member)),
										to:   target.Member,
										body: formatChainEscalationNotice(c, m, memberName, hs, obs, prevHops, now),
									})
									record(&hs, teamrun.HealStep{
										At:         now,
										Session:    c.ID,
										Member:     memberName,
										Action:     "escalate",
										Reason:     fmt.Sprintf("no turn %s after Enter for %s; notified %s (%s)", now.Sub(hs.EnterAt).Round(time.Second), hs.StallMsgID, target.Role, target.Member),
										MsgID:      hs.StallMsgID,
										ScreenHash: obs.ScreenHash,
									})
								} else {
									hs.OwnerEscalatedAt = now
									if hs.EscalatedAt.IsZero() {
										hs.EscalatedAt = now
									}
									record(&hs, teamrun.HealStep{
										At:         now,
										Session:    c.ID,
										Member:     memberName,
										Action:     "escalate",
										Reason:     fmt.Sprintf("no turn %s after Enter for %s and nobody left in chain; shown in Needs you", now.Sub(hs.EnterAt).Round(time.Second), hs.StallMsgID),
										MsgID:      hs.StallMsgID,
										ScreenHash: obs.ScreenHash,
									})
								}
							}
						}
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
