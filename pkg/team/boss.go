// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package team

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/steward"
)

// Boss is the resolved supervisor for an agent. Role is never empty:
// "conductor:<N>", an assigned role label, "member:<name>", "steward",
// "assistant", or "owner".
// Running reports whether this direct boss is currently running.
// Watched reports whether this direct boss or a higher agent seat
// (steward or assistant) is currently running above the agent.
type Boss struct {
	Kind    string `json:"kind"`              // manager, assigned, starter, steward, assistant, owner
	Role    string `json:"role"`              // conductor:<N>, role label, member:<name>, steward, assistant, owner
	Member  string `json:"member,omitempty"`  // canonical member name if known
	Running bool   `json:"running,omitempty"` // direct boss is running now
	Watched bool   `json:"watched,omitempty"` // an agent above is running now
}

// IsAgent reports whether the resolved boss is an agent role or member rather
// than the owner.
func (b Boss) IsAgent() bool {
	return b.Role != "" && b.Role != "owner"
}

// BossContext supplies the team snapshot used by BossOf.
type BossContext struct {
	Members        map[string]Member
	Steward        string
	StewardRunning bool
	Assistant      string
	Managers       map[int64]string
	RoleOf         map[string]string
}

func defaultStewardMember(time.Time) string {
	dir, err := steward.DefaultDir()
	if err != nil {
		return ""
	}
	auth, err := steward.PeekAuthority(dir)
	if err != nil || auth.Vacant || auth.Epoch == 0 {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dir, "session.json"))
	if err != nil {
		return ""
	}
	var s struct {
		Agent         string `json:"agent"`
		SupervisorPID int    `json:"supervisor_pid"`
		Epoch         uint64 `json:"epoch"`
		SeatHeld      *bool  `json:"seat_held"`
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return ""
	}
	if s.SeatHeld != nil && !*s.SeatHeld {
		return ""
	}
	agent := strings.TrimSpace(s.Agent)
	if agent == "" || s.Epoch == 0 || s.Epoch != auth.Epoch || s.SupervisorPID <= 0 || !room.PidAlive(s.SupervisorPID) {
		return ""
	}
	return agent
}

// RunningSteward returns the canonical member name of the running steward when
// its supervisor session record is live and matches the current seat's epoch.
func RunningSteward() string {
	if StewardMember == nil {
		return ""
	}
	return strings.TrimSpace(StewardMember(time.Now()))
}

func normAgent(s string) string {
	s = strings.TrimSpace(s)
	for _, prefix := range []string{"dhnt:agent/", "DHNT:AGENT/"} {
		if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
			s = s[len(prefix):]
			break
		}
	}
	return strings.ToLower(strings.TrimSpace(s))
}

func sameAgent(a, b string) bool {
	na, nb := normAgent(a), normAgent(b)
	return na != "" && na == nb
}

// hostParent gives the same reporting line to every session and sprint of a host officer.
func hostParent(m Member, ctx BossContext) string {
	if slices.Contains(m.Seats, "assistant") || sameAgent(m.Name, ctx.Assistant) {
		return "owner"
	}
	if slices.Contains(m.Seats, "steward") || sameAgent(m.Name, ctx.Steward) {
		return "assistant"
	}
	return ""
}

// BossOf returns the boss of agent m and never returns an empty Role:
//  1. Never self, no cycles: assistant -> owner; steward -> assigned assistant else owner.
//  2. On a sprint (unless m holds that sprint's conductor seat): its sprint manager ("conductor:<N>").
//  3. Outside a sprint with an explicitly assigned boss: that boss.
//  4. Outside a sprint: the running agent that gave the work (walking departed starters),
//     else the running steward (also for a session the owner opened),
//     else the running personal assistant,
//     else the owner.
func BossOf(m Member, ctx BossContext) Boss {
	byKey := make(map[string]Member, len(ctx.Members))
	nickToKey := map[string]string{}
	sessToKey := map[string]string{}
	managers := map[int64]string{}
	for sprint, name := range ctx.Managers {
		if strings.TrimSpace(name) != "" {
			managers[sprint] = strings.TrimSpace(name)
		}
	}
	roleOf := map[string]string{}
	for k, v := range ctx.RoleOf {
		if nk := normAgent(k); nk != "" && v != "" {
			roleOf[nk] = v
		}
	}
	seatSteward, seatAssistant := "", ""
	for _, row := range ctx.Members {
		k := normAgent(row.Name)
		if k == "" {
			continue
		}
		if cur, ok := byKey[k]; !ok || !cur.Working() && row.Working() {
			byKey[k] = row
		}
		if nk := normAgent(row.Nick); nk != "" {
			if _, exists := nickToKey[nk]; !exists || row.Working() {
				nickToKey[nk] = k
			}
		}
		if sk := normAgent(row.Session); sk != "" {
			sessToKey[sk] = k
		}
		for _, seat := range row.Seats {
			switch {
			case seat == "steward" && seatSteward == "":
				seatSteward = row.Name
			case seat == "assistant" && seatAssistant == "":
				seatAssistant = row.Name
			case strings.HasPrefix(seat, "conductor:"):
				if n, err := strconv.ParseInt(strings.TrimPrefix(seat, "conductor:"), 10, 64); err == nil && n > 0 {
					if managers[n] == "" || row.Working() {
						managers[n] = row.Name
					}
				}
			}
		}
	}

	lookup := func(name string) (Member, bool) {
		k := normAgent(name)
		if k == "" {
			return Member{}, false
		}
		if found, ok := byKey[k]; ok {
			return found, true
		}
		if mapped, ok := sessToKey[k]; ok {
			if found, ok := byKey[mapped]; ok {
				return found, true
			}
		}
		if mapped, ok := nickToKey[k]; ok {
			if found, ok := byKey[mapped]; ok {
				return found, true
			}
		}
		return Member{}, false
	}

	stewardName := strings.TrimSpace(ctx.Steward)
	stewardRunning := ctx.StewardRunning
	if stewardName == "" {
		stewardName = seatSteward
	}
	if stewardName != "" {
		if found, ok := lookup(stewardName); ok {
			stewardName = found.Name
			if found.Working() {
				stewardRunning = true
			}
		}
	}

	assistantName := strings.TrimSpace(ctx.Assistant)
	assistantRunning := false
	if assistantName == "" {
		assistantName = seatAssistant
	}
	if assistantName != "" {
		if found, ok := lookup(assistantName); ok {
			assistantName = found.Name
			assistantRunning = found.Working()
		}
	}

	self := strings.TrimSpace(m.Name)
	if found, ok := lookup(self); ok {
		self = found.Name
	}
	selfKey := normAgent(self)
	isSelf := func(name string) bool {
		if sameAgent(name, self) || sameAgent(name, m.Name) || (m.Session != "" && sameAgent(name, m.Session)) {
			return true
		}
		if found, ok := lookup(name); ok {
			return sameAgent(found.Name, self)
		}
		return false
	}

	isAssistant := slices.Contains(m.Seats, "assistant") || sameAgent(self, assistantName)
	if isAssistant {
		return Boss{Kind: "owner", Role: "owner"}
	}

	isSteward := slices.Contains(m.Seats, "steward") || sameAgent(self, stewardName)
	if isSteward {
		if assistantName != "" && !sameAgent(assistantName, self) {
			return Boss{Kind: "assistant", Role: "assistant", Member: assistantName, Running: assistantRunning, Watched: assistantRunning}
		}
		return Boss{Kind: "owner", Role: "owner"}
	}

	upper := func() (Boss, bool) {
		if stewardRunning && !sameAgent(stewardName, self) {
			return Boss{Kind: "steward", Role: "steward", Member: stewardName, Running: true, Watched: true}, true
		}
		if assistantRunning && !sameAgent(assistantName, self) {
			return Boss{Kind: "assistant", Role: "assistant", Member: assistantName, Running: true, Watched: true}, true
		}
		return Boss{}, false
	}

	fallbackUpper := func() Boss {
		if b, ok := upper(); ok {
			return b
		}
		return Boss{Kind: "owner", Role: "owner"}
	}

	// reachesSelf reports whether following candidate's own upward chain
	// (sprint manager, assigned boss, or starter — through running AND idle
	// rows) leads back to self.
	reachesSelf := func(candidate Member) bool {
		if selfKey == "" {
			return false
		}
		visited := map[string]bool{}
		cur := candidate
		for {
			ck := normAgent(cur.Name)
			if ck == "" {
				return false
			}
			if ck == selfKey || isSelf(cur.Name) {
				return true
			}
			if visited[ck] {
				return false
			}
			visited[ck] = true

			if slices.Contains(cur.Seats, "assistant") || sameAgent(cur.Name, assistantName) {
				return false
			}
			if slices.Contains(cur.Seats, "steward") || sameAgent(cur.Name, stewardName) {
				return false
			}

			var nextName string
			if cur.Sprint > 0 {
				sprintRole := fmt.Sprintf("conductor:%d", cur.Sprint)
				mgrName := managers[cur.Sprint]
				if slices.Contains(cur.Seats, sprintRole) || (mgrName != "" && sameAgent(cur.Name, mgrName)) {
					return false
				}
				nextName = mgrName
			} else if assigned := strings.TrimSpace(cur.AssignedBoss); assigned != "" {
				low := strings.ToLower(assigned)
				switch {
				case low == "owner", low == "steward", low == "assistant":
					return false
				case strings.HasPrefix(low, "conductor:"):
					if n, err := strconv.ParseInt(strings.TrimPrefix(low, "conductor:"), 10, 64); err == nil && n > 0 {
						nextName = managers[n]
					}
				default:
					nextName = assigned
				}
			} else {
				nextName = cur.Starter
			}

			if strings.TrimSpace(nextName) == "" {
				return false
			}
			if isSelf(nextName) {
				return true
			}
			next, ok := lookup(nextName)
			if !ok {
				return false
			}
			cur = next
		}
	}

	roleForMember := func(p Member) string {
		if sameAgent(p.Name, assistantName) || slices.Contains(p.Seats, "assistant") {
			return "assistant"
		}
		if sameAgent(p.Name, stewardName) || slices.Contains(p.Seats, "steward") {
			return "steward"
		}
		if r := roleOf[normAgent(p.Name)]; r != "" {
			return r
		}
		if len(p.Seats) > 0 {
			return p.Seats[0]
		}
		return "member:" + p.Name
	}

	if m.Sprint > 0 {
		sprintRole := fmt.Sprintf("conductor:%d", m.Sprint)
		mgrName := managers[m.Sprint]
		isManager := slices.Contains(m.Seats, sprintRole) || (mgrName != "" && isSelf(mgrName))
		if isManager {
			return fallbackUpper()
		}
		mgrRunning := false
		if mgrName != "" && !isSelf(mgrName) {
			if mgr, ok := lookup(mgrName); ok {
				if reachesSelf(mgr) {
					return fallbackUpper()
				}
				mgrName = mgr.Name
				mgrRunning = mgr.Working()
			}
		} else if isSelf(mgrName) {
			mgrName = ""
		}
		_, watchedAbove := upper()
		return Boss{
			Kind:    "manager",
			Role:    sprintRole,
			Member:  mgrName,
			Running: mgrRunning,
			Watched: mgrRunning || watchedAbove,
		}
	}

	if assigned := strings.TrimSpace(m.AssignedBoss); assigned != "" {
		if strings.EqualFold(assigned, "owner") {
			return Boss{Kind: "owner", Role: "owner"}
		}
		_, watchedAbove := upper()
		low := strings.ToLower(assigned)
		switch {
		case low == "steward":
			return Boss{Kind: "assigned", Role: "steward", Member: stewardName, Running: stewardRunning, Watched: stewardRunning || watchedAbove}
		case low == "assistant":
			return Boss{Kind: "assigned", Role: "assistant", Member: assistantName, Running: assistantRunning, Watched: assistantRunning}
		case strings.HasPrefix(low, "conductor:"):
			mgrName := ""
			mgrRunning := false
			if n, err := strconv.ParseInt(strings.TrimPrefix(low, "conductor:"), 10, 64); err == nil && n > 0 {
				mgrName = managers[n]
				if slices.Contains(m.Seats, low) || (mgrName != "" && isSelf(mgrName)) {
					return fallbackUpper()
				}
				if mgrName != "" {
					if mgr, ok := lookup(mgrName); ok {
						if reachesSelf(mgr) {
							return fallbackUpper()
						}
						mgrName = mgr.Name
						mgrRunning = mgr.Working()
					}
				}
			}
			return Boss{Kind: "assigned", Role: low, Member: mgrName, Running: mgrRunning, Watched: mgrRunning || watchedAbove}
		default:
			if isSelf(assigned) {
				return fallbackUpper()
			}
			if p, ok := lookup(assigned); ok {
				if isSelf(p.Name) || reachesSelf(p) {
					return fallbackUpper()
				}
				return Boss{Kind: "assigned", Role: roleForMember(p), Member: p.Name, Running: p.Working(), Watched: p.Working() || watchedAbove}
			}
			return Boss{Kind: "assigned", Role: assigned, Running: false, Watched: watchedAbove}
		}
	}

	starter := m.Starter
	seen := map[string]bool{}
	if selfKey != "" {
		seen[selfKey] = true
	}
	for starter != "" {
		k := normAgent(starter)
		if k == "" || seen[k] {
			break
		}
		seen[k] = true
		p, ok := lookup(starter)
		if !ok {
			break
		}
		if p.Working() && !isSelf(p.Name) && !reachesSelf(p) {
			return Boss{
				Kind:    "starter",
				Role:    roleForMember(p),
				Member:  p.Name,
				Running: true,
				Watched: true,
			}
		}
		starter = p.Starter
	}

	return fallbackUpper()
}

// peekGraph loads the team graph without taking locks or mutating roles.json.
func peekGraph(now time.Time) graph {
	r := roster{Roles: make(map[string]Role)}
	if path, err := storePath(); err == nil {
		if loaded, err := load(path); err == nil {
			r = loaded
			r.refresh(now)
		}
	}
	fixed, err := spine(now, r)
	if err != nil {
		return nil
	}
	return fixed.withCustom(r, now)
}

func buildBossContext(g graph, rows []Member, now time.Time) BossContext {
	byName := make(map[string]Member, len(rows))
	managers := map[int64]string{}
	roleOf := map[string]string{}
	for _, m := range rows {
		if m.Name == "" {
			continue
		}
		if cur, ok := byName[m.Name]; !ok || !cur.Working() && m.Working() {
			byName[m.Name] = m
		}
		for _, seat := range m.Seats {
			if roleOf[m.Name] == "" || seat == "assistant" || seat == "steward" {
				roleOf[m.Name] = seat
			}
			if nStr, ok := strings.CutPrefix(seat, "conductor:"); ok {
				if n, err := strconv.ParseInt(nStr, 10, 64); err == nil && n > 0 {
					if managers[n] == "" || m.Working() {
						managers[n] = m.Name
					}
				}
			}
		}
	}
	stewardName := ""
	stewardRunning := false
	if StewardMember != nil {
		if agent := strings.TrimSpace(StewardMember(now)); agent != "" {
			stewardName = agent
			stewardRunning = true
		}
	}
	assistantName := ""
	if g != nil {
		if e, ok := g["assistant"]; ok && strings.TrimSpace(e.Holder) != "" {
			assistantName = strings.TrimSpace(e.Holder)
		}
		if stewardName == "" {
			if e, ok := g["steward"]; ok && strings.TrimSpace(e.Holder) != "" {
				stewardName = strings.TrimSpace(e.Holder)
			}
		}
		for label, entry := range g {
			if nStr, ok := strings.CutPrefix(label, "conductor:"); ok && strings.TrimSpace(entry.Holder) != "" {
				if n, err := strconv.ParseInt(nStr, 10, 64); err == nil && n > 0 && managers[n] == "" {
					managers[n] = strings.TrimSpace(entry.Holder)
				}
			}
		}
	}
	return BossContext{
		Members:        byName,
		Steward:        stewardName,
		StewardRunning: stewardRunning,
		Assistant:      assistantName,
		Managers:       managers,
		RoleOf:         roleOf,
	}
}

// PeekBossContext returns a read-only snapshot of the team and its members for
// resolving bosses without participating in seat maintenance.
func PeekBossContext(now time.Time) (BossContext, []Member, error) {
	g := peekGraph(now)
	rows, err := members(g)
	if err != nil {
		return BossContext{}, nil, err
	}
	return buildBossContext(g, rows, now), rows, nil
}
