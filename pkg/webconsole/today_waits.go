// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
)

// Terminal waits appear in Needs you and chat. Only the terminal accepts answers.

var (
	waitStillFor = 3 * time.Second
	waitQuietFor = 2 * time.Minute
)

type waitTracker struct {
	mu   sync.Mutex
	seen map[string]waitSeen
}

type waitSeen struct {
	key   string
	since time.Time
}

// observe records the session's current bottom screen and returns when
// that exact screen first appeared. Keep the same instant for both reads.
func (t *waitTracker) observe(session, screen string, now time.Time) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seen == nil {
		t.seen = map[string]waitSeen{}
	}
	s, ok := t.seen[session]
	if !ok || s.key != screen {
		t.seen[session] = waitSeen{key: screen, since: now}
		return now
	}
	return s.since
}

func (t *waitTracker) prune(live map[string]bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k := range t.seen {
		if !live[k] {
			delete(t.seen, k)
		}
	}
}

func isBareToolName(name, cardTool string) bool {
	n := strings.TrimSpace(name)
	if n == "" {
		return true
	}
	if cardTool != "" && strings.EqualFold(n, strings.TrimSpace(cardTool)) {
		return true
	}
	switch strings.ToLower(n) {
	case "claude", "claude code", "codex", "gemini", "agy", "muse", "agent":
		return true
	}
	if cardTool != "" {
		if t, ok := fleet.New().Tool(cardTool); ok && t.Display != "" && strings.EqualFold(n, t.Display) {
			return true
		}
	}
	return false
}

func waitAgentName(seat meet.TodaySeat) string {
	card := seat.Window()
	member := strings.TrimSpace(card.Member)
	if member == "" && strings.HasPrefix(seat.ID, "member:") {
		member = strings.TrimSpace(strings.TrimPrefix(seat.ID, "member:"))
	}
	if member != "" {
		if a, ok := fleet.New().Agent(member); ok {
			if nick := strings.TrimSpace(a.NickName()); !isBareToolName(nick, card.Tool) {
				return nick
			}
		}
		if nick := strings.TrimSpace(card.Nick); nick != "" && nick != card.ID && !isBareToolName(nick, card.Tool) {
			return nick
		}
		if !isBareToolName(member, card.Tool) {
			return member
		}
	}
	if nick := strings.TrimSpace(card.Nick); nick != "" && nick != card.ID && !isBareToolName(nick, card.Tool) {
		return nick
	}
	if name := strings.TrimSpace(seat.Name); !isBareToolName(name, card.Tool) {
		return name
	}
	if id := strings.TrimSpace(card.ID); id != "" {
		return id
	}
	if id, ok := strings.CutPrefix(seat.ID, "session:"); ok && strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	if name := strings.TrimSpace(seat.Name); name != "" {
		return name
	}
	return "Agent"
}

func memberWaitName(m team.Member, c room.Card) string {
	if nick := strings.TrimSpace(m.Nick); !isBareToolName(nick, c.Tool) {
		return nick
	}
	if name := strings.TrimSpace(m.Name); !isBareToolName(name, c.Tool) {
		return name
	}
	if member := strings.TrimSpace(c.Member); !isBareToolName(member, c.Tool) {
		return member
	}
	if id := strings.TrimSpace(c.ID); id != "" {
		return id
	}
	return "Agent"
}

// personOnly tells the questions no agent can answer for the person: a
// permission and a sign-in. The chain of command never holds one back.
func personOnly(kind string) bool {
	return kind == string(agentpty.WaitKindPermission) || kind == string(agentpty.WaitKindSignIn)
}

// asksPersonOnly reads the screen of a member whose terminal the page cannot
// control, so its question is not among the terminal waits.
func asksPersonOnly(m team.Member, c room.Card) bool {
	if m.OneShot || m.Activity != "waiting_owner" {
		return false
	}
	tail, err := agentpty.ReadWaitTail(c.LogPath)
	if err != nil {
		return false
	}
	p, ok := agentpty.ParseWait(agentpty.WaitScreen(tail, c.Cols, c.Rows))
	return ok && personOnly(string(p.Kind))
}

// startersByName picks, per member name, the row that best answers "is this
// name running right now": a working row when one exists, else any row (its
// Starter still names who to ask next if this name is not it).
func startersByName(members []team.Member) map[string]team.Member {
	out := map[string]team.Member{}
	for _, m := range members {
		if m.Name == "" {
			continue
		}
		if cur, ok := out[m.Name]; !ok || !cur.Working() && m.Working() {
			out[m.Name] = m
		}
	}
	return out
}

// heldByRunningStarter walks the chain of starters above a member: if the
// starter still runs, it holds this wait and the owner does not see it yet.
// If the starter is gone, its own starter is asked in turn. A cycle or an
// unknown name ends the walk with nobody above running, so the owner gets
// it, as today.
func heldByRunningStarter(starter string, byName map[string]team.Member) bool {
	seen := map[string]bool{}
	for starter != "" && !seen[starter] {
		seen[starter] = true
		m, ok := byName[starter]
		if !ok {
			return false
		}
		if m.Working() {
			return true
		}
		starter = m.Starter
	}
	return false
}

// heldAbove reports whether an agent (not the owner) is the boss of m under
// the single team.BossOf rule.
func heldAbove(m team.Member, byName map[string]team.Member) bool {
	return bossOf(m, byName).IsAgent()
}

var (
	currentAssistant = team.CurrentAssistant
	currentSteward   = team.RunningSteward
)

func bossOf(m team.Member, byName map[string]team.Member) team.Boss {
	assistant, _ := currentAssistant()
	steward := currentSteward()
	return team.BossOf(m, team.BossContext{
		Members:        byName,
		Steward:        steward,
		StewardRunning: steward != "",
		Assistant:      assistant,
	})
}

func (s *server) bossSnapshot(now time.Time) (team.BossContext, []team.Member) {
	ctx, members, err := team.PeekBossContext(now)
	if err != nil {
		members, _ = team.PeekMembers()
		ctx = team.BossContext{Members: startersByName(members)}
	}
	if name, _ := currentAssistant(); name != "" {
		ctx.Assistant = name
	}
	if name := currentSteward(); name != "" {
		ctx.Steward = name
		ctx.StewardRunning = true
	}
	return ctx, members
}

func memberForCard(card room.Card) team.Member {
	name := card.Member
	if name == "" {
		name = card.ID
	}
	return team.Member{
		Name:    name,
		Session: card.ID,
		State:   "live",
		Starter: card.LaunchedBy,
		Sprint:  card.Sprint,
	}
}

// Both Needs reads apply the same terminal rights before exposing a
// terminal wait, including its session key and light summary.
func (s *server) visibleWaits(r *http.Request, now time.Time, asking map[string]bool) []needView {
	waits := s.terminalWaits(now)
	visible := waits[:0]
	ctx, members := s.bossSnapshot(now)
	work := map[string]team.Member{}
	for _, m := range members {
		if m.WindowKey != "" && m.Working() {
			work[m.WindowKey] = m
		}
	}
	handed := handedQuestions(now) // these show as their own request
	has := func(id string) bool { _, ok := handed[id]; return ok && id != "" }
	unwatchedCount := 0
	var unwatchedSince time.Time
	recordUnwatched := func(since time.Time) {
		unwatchedCount++
		if unwatchedSince.IsZero() || (!since.IsZero() && since.Before(unwatchedSince)) {
			unwatchedSince = since
		}
	}
	for _, w := range waits {
		card, ok := meet.TodayWindow(w.SessionKey)
		if !ok || !s.canWriteTerminal(r, card) {
			delete(work, w.SessionKey)
			continue
		}
		if w.WaitKind == string(agentpty.WaitKindPermission) && (has(card.ID) || has(card.Nick)) {
			delete(work, w.SessionKey)
			continue
		}
		m, hasMember := work[w.SessionKey]
		if !hasMember {
			m = memberForCard(card)
		}
		if personOnly(w.WaitKind) {
			delete(work, w.SessionKey)
			visible = append(visible, w)
			continue
		}
		if hasMember && w.WaitKind == "quiet" && m.Activity != "quiet" {
			continue
		}
		delete(work, w.SessionKey)
		boss := team.BossOf(m, ctx)
		if boss.Watched {
			continue
		}
		since := w.Created
		if hasMember && w.WaitKind == "quiet" {
			since = m.LastOutput
			if since.Before(m.Since) {
				since = m.Since
			}
		}
		recordUnwatched(since)
	}
	if s.localViewer(r, false) {
		for _, m := range work {
			if m.Activity != "quiet" && m.Activity != "waiting_owner" {
				continue
			}
			// An approval already has its own answer controls and count.
			if m.Activity == "waiting_owner" && (asking[m.Session] || asking[m.Name] || m.Nick != "" && asking[m.Nick]) {
				continue
			}
			c, ok := room.PeekMember(m.Session)
			if !ok || !room.LocalOwner(c) || team.WindowKey(c) != m.WindowKey {
				continue
			}
			if asksPersonOnly(m, c) {
				name := memberWaitName(m, c)
				since := m.LastOutput
				if since.Before(m.Since) {
					since = m.Since
				}
				id := waitID(m.WindowKey, m.Activity+since.UTC().Format(time.RFC3339Nano))
				visible = append(visible, needView{ID: id, Short: id[:8], Kind: "waiting", Title: name + " waits for your answer", State: "open", Urgency: "high", Created: since, WaitKind: "member", SessionKey: m.WindowKey, WaitAgent: name})
				continue
			}
			boss := team.BossOf(m, ctx)
			if boss.Watched {
				continue
			}
			since := m.LastOutput
			if since.Before(m.Since) {
				since = m.Since
			}
			recordUnwatched(since)
		}
	}
	if unwatchedCount > 0 {
		if unwatchedSince.IsZero() {
			unwatchedSince = now
		}
		title := "Nobody is running to look after waiting agents"
		if unwatchedCount == 1 {
			title = "Nobody is running to look after a waiting agent"
		}
		id := "wait-unwatched"
		visible = append(visible, needView{
			ID:        id,
			Short:     id[:8],
			Kind:      "waiting",
			Title:     title,
			State:     "open",
			Urgency:   "high",
			Created:   unwatchedSince,
			WaitKind:  "unwatched",
			WaitAgent: "Team",
		})
	}
	ownerViewer, _ := s.boardAnswerer(r)
	if s.localViewer(r, false) || (ownerViewer != "" && !coopauth.ArrivedViaCloud(r)) {
		if healStates, err := teamrun.LoadHealSessions(); err == nil {
			type ownerStuckEntry struct {
				windowKey     string
				name          string
				restartTarget string
				ownerAt       time.Time
				directOwner   bool
			}
			var stuck []ownerStuckEntry
			for _, hs := range healStates {
				if hs.OwnerEscalatedAt.IsZero() || hs.Session == "" {
					continue
				}
				c, ok := room.PeekMember(hs.Session)
				if !ok || !room.LocalOwner(c) || c.Turn.Active(now) {
					continue
				}
				if hs.PID != 0 && c.PID != hs.PID || hs.HolderStart != "" && c.HolderStart != hs.HolderStart {
					continue
				}
				m, hasM := work[team.WindowKey(c)]
				if !hasM {
					m = memberForCard(c)
				}
				name := memberWaitName(m, c)
				restartTarget := strings.TrimSpace(hs.Member)
				if restartTarget == "" {
					restartTarget = c.ID
				}
				stuck = append(stuck, ownerStuckEntry{
					windowKey:     team.WindowKey(c),
					name:          name,
					restartTarget: restartTarget,
					ownerAt:       hs.OwnerEscalatedAt,
					directOwner:   !team.BossOf(m, ctx).IsAgent(),
				})
			}
			if len(stuck) > 0 {
				sort.SliceStable(stuck, func(i, j int) bool {
					if stuck[i].directOwner != stuck[j].directOwner {
						return stuck[i].directOwner
					}
					if !stuck[i].ownerAt.Equal(stuck[j].ownerAt) {
						return stuck[i].ownerAt.Before(stuck[j].ownerAt)
					}
					return stuck[i].windowKey < stuck[j].windowKey
				})
				chosen := stuck[0]
				created := chosen.ownerAt
				for _, e := range stuck[1:] {
					if e.ownerAt.Before(created) {
						created = e.ownerAt
					}
				}
				title := fmt.Sprintf("%s has not started a turn for an open message", chosen.name)
				if len(stuck) > 1 {
					title = fmt.Sprintf("%s and %d more agents have not started a turn for an open message", chosen.name, len(stuck)-1)
				}
				id := waitID(chosen.windowKey, fmt.Sprintf("stuck.%d", created.UnixNano()))
				visible = append(visible, needView{
					ID:          id,
					Short:       id[:min(8, len(id))],
					Kind:        "waiting",
					Title:       title,
					State:       "open",
					Urgency:     "high",
					Created:     created,
					AgeSeconds:  int(now.Sub(created).Seconds()),
					WaitKind:    "stuck",
					SessionKey:  chosen.windowKey,
					WaitAgent:   chosen.name,
					RestartName: chosen.restartTarget,
				})
			}
		}
	}
	sort.SliceStable(visible, func(i, j int) bool { return visible[i].Created.Before(visible[j].Created) })
	return visible
}

// terminalWaits is the board's terminal entries for this moment: one per
// live session whose screen has stood still at a recognised prompt, plus
// one quiet entry per live session still past the quiet bound with no
// prompt and no finished turn. Reading a capture never types anything.
func (s *server) terminalWaits(now time.Time) []needView {
	seats, err := meet.TodaySeats()
	if err != nil {
		return nil
	}
	return s.seatWaits(seats, now)
}

func (s *server) seatWaits(seats []meet.TodaySeat, now time.Time) []needView {
	live := map[string]bool{}
	var out []needView
	for _, seat := range seats {
		if !seat.Live || seat.SessionKey == "" {
			continue
		}
		card := seat.Window()
		// ACP answers may quote prompts. They are never keyboard questions.
		if card.LogPath == "" || room.HasCapability(card, room.CapReplyText) || !terminalAccess(card).Watch {
			continue
		}
		live[seat.SessionKey] = true
		tail, err := agentpty.ReadWaitTail(card.LogPath)
		if err != nil || strings.TrimSpace(agentpty.ScreenText(tail)) == "" {
			continue
		}
		tail = agentpty.WaitScreen(tail, card.Cols, card.Rows)
		created := s.waits.observe(seat.SessionKey, agentpty.WaitScreenKey(tail), now)
		still := now.Sub(created)
		name := waitAgentName(seat)
		if p, ok := agentpty.ParseWait(tail); ok {
			if still < waitStillFor {
				continue
			}
			out = append(out, waitNeedView(seat, name, p, created, now))
			continue
		}
		if still < waitQuietFor || agentpty.IsComposerScreen(tail) {
			continue
		}
		if hs, ok := teamrun.LookupHealSession(card.ID, card.PID, card.HolderStart); ok && (hs.Unknown || !hs.FreeSince.IsZero()) {
			continue
		}
		minutes := int(still / time.Minute)
		if minutes < 1 {
			minutes = 1
		}
		word := "minutes"
		if minutes == 1 {
			word = "minute"
		}
		quietID := waitID(seat.SessionKey, fmt.Sprintf("quiet.%d", created.UnixNano()))
		out = append(out, needView{
			ID: quietID, Short: quietID[:min(8, len(quietID))],
			Kind: "waiting", Title: fmt.Sprintf("%s has been quiet for %d %s; look at its terminal", name, minutes, word),
			State: "open", Urgency: "high",
			Created: created, AgeSeconds: int(now.Sub(created).Seconds()),
			WaitKind: "quiet", SessionKey: seat.SessionKey, WaitAgent: name,
		})
	}
	s.waits.prune(live)
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

func waitNeedView(seat meet.TodaySeat, name string, p agentpty.WaitPrompt, created, now time.Time) needView {
	// Repeating the same question after a screen change is a new arrival.
	fingerprint := fmt.Sprintf("%s.%d", p.Fingerprint(), created.UnixNano())
	id := waitID(seat.SessionKey, fingerprint)
	v := needView{
		ID: id, Short: id[:min(8, len(id))],
		Kind: "waiting", State: "open", Urgency: "high",
		Created: created, AgeSeconds: int(now.Sub(created).Seconds()),
		WaitKind: string(p.Kind), SessionKey: seat.SessionKey, WaitAgent: name,
	}
	if p.Sensitive || p.Kind == agentpty.WaitKindSignIn {
		v.Title = name + " needs a sign-in"
	} else {
		v.Title = name + " waits for your answer"
		v.NeedContext.Description = p.Question
	}
	return v
}

// waitID names one shown prompt. The fingerprint rides in the ID, so a
// changed prompt is a different entry and the old one simply leaves.
func waitID(sessionKey, fingerprint string) string {
	return "wait-" + sessionKey + "-" + fingerprint
}

// canWriteTerminal is the terminal's own write check, reused unchanged:
// a paired phone that may hold this terminal's keyboard, or the
// signed-in local owner who may open it.
func (s *server) canWriteTerminal(r *http.Request, card room.Card) bool {
	if !terminalAccess(card).Control {
		return false
	}
	if _, phone := s.phoneViewer(r, false); phone {
		return true
	}
	return s.localViewer(r, false)
}
