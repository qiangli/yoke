// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/resources"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamctl"
	"github.com/qiangli/yoke/pkg/teamrun"
	"github.com/qiangli/yoke/pkg/weave"
)

const teamMaxBody = 16 * 1024

// teamPoolOpen opens the local agent pool the same way the command does: with
// the members it can run and the backend that ends their sessions. Tests may
// point it at a fake pool in a sandbox home.
var teamPoolOpen = resources.OpenAgentPool

// teamMemberView is the public Team page record for one member. It carries no
// session token, lease token, model identifier or internal id.
type teamMemberView struct {
	Progress     string                        `json:"progress,omitempty"`
	Pending      bool                          `json:"pending,omitempty"`
	Groups       map[string]teamctl.GroupOrder `json:"groups,omitempty"`
	Actions      []string                      `json:"actions,omitempty"`
	Sessions     int                           `json:"sessions,omitempty"`
	Todo         string                        `json:"todo,omitempty"`
	Outside      bool                          `json:"outside,omitempty"`
	State        string                        `json:"state"`
	LastOutput   time.Time                     `json:"last_output,omitzero"`
	FreeSince    time.Time                     `json:"free_since,omitzero"`
	Starter      string                        `json:"starter,omitempty"`
	ReportsTo    string                        `json:"reports_to,omitempty"`
	OneShot      bool                          `json:"one_shot,omitempty"`
	Window       string                        `json:"window,omitempty"`
	StopSprint   int64                         `json:"stop_sprint"`
	Leased       bool                          `json:"leased"`
	Label        string                        `json:"label,omitempty"`
	AgentKey     string                        `json:"agent_key"`
	Name         string                        `json:"name"`
	Nick         string                        `json:"nick"`
	Tool         string                        `json:"tool,omitempty"`
	App          string                        `json:"app"`
	Band         int                           `json:"band,omitempty"`
	Badge        *team.Badge                   `json:"badge,omitempty"`
	Sprint       int64                         `json:"sprint,omitempty"`
	Working      bool                          `json:"working"`
	Task         string                        `json:"task,omitempty"`
	Since        time.Time                     `json:"since,omitzero"`
	StopState    string                        `json:"stop_state,omitempty"`
	StopReason   string                        `json:"stop_reason,omitempty"`
	StopReset    time.Time                     `json:"stop_reset,omitzero"`
	StopInferred bool                          `json:"stop_inferred,omitempty"`
}

// Device reads reach this gate only after a live Team grant was verified.
// The managed listener has checked its exact network address and port.
func (s *server) teamGate(w http.ResponseWriter, r *http.Request, write bool) bool {
	if d, paired := pairedDevice(r); paired {
		if !write && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if r.URL.Path == "/api/team" {
				if _, ok := s.livePhoneDevice(r, false, false); ok {
					return true
				}
			}
			if r.URL.Path == "/api/today/chat/projects" {
				if _, ok := s.livePhoneDevice(r, false, true); ok {
					return true
				}
			}
		}
		if write {
			if action, allowed := phoneTeamActionFor(r); allowed {
				requireToday := action == "start"
				if live, ok := s.livePhoneDevice(r, true, requireToday); ok {
					if !isJSONContentType(r) {
						auditPhoneTeam(action, live, "refused_content_type", "")
						writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"ok": false, "error": "Send a JSON request."})
						return false
					}
					return true
				}
				auditPhoneTeam(action, d, "refused_grant_or_origin", "")
				http.Error(w, "Team request refused", http.StatusForbidden)
				return false
			}
		}
		auditPhoneTeam("denied", d, "refused_route", "")
		http.Error(w, "Team request refused", http.StatusForbidden)
		return false
	}
	owner, why := s.boardAnswerer(r)
	if owner == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":               false,
			"sign_in_required": true,
			"sign_in_url":      "login?next=" + url.QueryEscape(teamReturn),
			"error":            "Sign in to see and manage your team.",
			"next":             why,
		})
		return false
	}
	_, ok := s.todayChatGate(w, r, write)
	return ok
}

func (s *server) handleTeamPage(w http.ResponseWriter, r *http.Request) {
	s.servePageFile(w, r, "team.html")
}

func (s *server) handleTeamGet(w http.ResponseWriter, r *http.Request) {
	if !s.teamGate(w, r, false) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if key := r.URL.Query().Get("preview"); key != "" {
		if !s.localViewer(r, false) {
			http.Error(w, "Not available", http.StatusForbidden)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"lines": memberPreview(key)})
		return
	}
	current, addable, err := team.TeamMemberList()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":    false,
			"error": "Could not load your team right now.",
		})
		return
	}
	_, paired := pairedDevice(r)
	// The members still help when the roles cannot be read.
	chain, err := teamChain(currentOSUser(), paired)
	if err != nil {
		log.Print("webconsole: could not read who reports to whom: ", err)
	}
	members := make([]teamMemberView, 0, len(current))
	lines := make([]team.ReportLine, len(chain))
	for i, row := range chain {
		lines[i] = row.ReportLine
	}

	now := time.Now()
	for _, work := range team.GroupWork(current) {
		m := work.Member
		if !m.Bench && (paired || !m.Working() && len(m.Seats) == 0) {
			continue
		}

		nick := strings.TrimSpace(m.Nick)
		if nick == "" {
			nick = m.Name
		}
		// The icon must open the launch that owns the question. Keep
		// the normal chat preference for stopped and one-shot sessions.
		target := work.Newest
		if m.Activity == "waiting_owner" && m.WindowKey != "" && m.Turn == nil && !m.OneShot {
			target = m
		}
		v := teamMemberView{
			Label:      m.Label,
			AgentKey:   team.ConversationKey(m.Name),
			Name:       m.Name,
			Nick:       nick,
			Tool:       m.Tool,
			App:        team.FriendlyToolName(m.Tool),
			Band:       m.Level,
			Badge:      team.MemberBadge(m, lines),
			Working:    m.Working(),
			Leased:     work.Leased,
			StopSprint: work.StopSprint,
			Sessions:   len(work.Sessions),
			Outside:    !m.Bench,
			Todo:       m.Todo,
			State:      m.Activity,
			LastOutput: m.LastOutput,
			FreeSince:  m.FreeSince,
			Starter:    target.Starter,
			ReportsTo:  cmp.Or(target.ReportsTo, m.ReportsTo),
			OneShot:    target.OneShot,
			Window:     target.WindowKey,
			Task:       m.Task,
			Sprint:     m.Sprint,
			Since:      m.Since,
		}
		if m.Turn.Active(now) {
			v.StopState = m.Turn.State
			v.StopReason = m.Turn.Reason
			v.StopInferred = m.Turn.Inferred
			v.StopReset = m.Turn.Reset
			if v.StopReset.IsZero() {
				v.StopReset = m.Turn.WindowEnd
			}
		}
		members = append(members, v)
	}
	// "Show private" off: the same view as the Sprint page, on the phone too.
	public := publicOnly(r)
	write := writeJSON
	if public {
		write = writePublicJSON
		marks, _ := weave.LoadSprintVisibility()
		members, chain = publicTeam(members, chain, marks, weave.SprintUUIDs())
		addable = nil // the visitor's view manages nothing
	}
	if paired {
		live, ok := s.livePhoneDevice(r, false, false)
		if !ok {
			http.Error(w, "Team request refused", http.StatusForbidden)
			return
		}
		for i := range members {
			members[i].Todo, members[i].Task = "", ""
			members[i].Starter, members[i].ReportsTo, members[i].Window = "", "", ""
			members[i].LastOutput = time.Time{}
			members[i].StopReason = ""
		}
		if r.Context().Value(phoneConnKey{}) == nil || !live.TeamWrite || !s.scopeAllows(live.Scope, "/api/team/add") {
			write(w, http.StatusOK, map[string]any{"ok": true, "members": members, "chain": chain, "read_only": true, "facet": requestedFacet(r)})
			return
		}
		write(w, http.StatusOK, map[string]any{"ok": true, "members": members, "chain": chain, "addable": addable, "read_only": false, "can_manage": !public, "facet": requestedFacet(r)})
		return
	}
	// Keep the single Team member row. Today needs a separate address for
	// each background launch, including siblings of an interactive session.
	var counts *team.StatusCounts
	if cards, e := room.PeekMembers(); e == nil && err == nil {
		snapshot := team.CountCards(team.PageCards(cards, now))
		for _, r := range chain {
			if r.Kind == "manager" {
				snapshot.AddSprint(r.Column, r.ManagerStatus)
			}
		}
		counts = &snapshot
	}
	if public {
		counts = nil // they count every agent and the managers of private sprints
	}
	var background []map[string]any
	if s.localViewer(r, false) && !public {
		groups := map[string]map[string]teamctl.GroupOrder{}
		actions := teamctl.MemberActions(groups)
		state, _ := teamrun.Load()
		for i, m := range members {
			members[i].Actions = actions[m.Name]
			members[i].Groups = groups[m.Name]
			if state.Held(m.Name) {
				members[i].Progress = "Paused"
				for _, p := range state.Pauses {
					if p.Name == m.Name && !p.Ready {
						members[i].Progress = "Pause requested"
						break
					}
				}
			}
			if state.Named != nil && state.Named.State == teamrun.Stopping && state.Named.Target == m.Name {
				members[i].Progress = "Stopping…"
				members[i].Pending = true
				members[i].Actions = []string{"status"}
				continue
			}
			if raw, ok := s.namedResults.Load(m.Name); ok {
				p := raw.(namedProgress)
				if p.finished.IsZero() || time.Since(p.finished) < 5*time.Minute {
					if p.finished.IsZero() || !state.Held(m.Name) {
						members[i].Progress = p.message
					}
					members[i].Pending = p.finished.IsZero()
					if members[i].Pending {
						members[i].Actions = []string{"status"}
					}
				} else {
					s.namedResults.CompareAndDelete(m.Name, raw)
				}
			}
		}
		for _, m := range current {
			if c, ok := backgroundWindow(m); ok {
				background = append(background, map[string]any{
					"name": m.Name, "window": m.WindowKey, "terminal": terminalAccess(c),
					"reports_to": m.ReportsTo, "starter": m.Starter,
				})
			}
		}
	}
	write(w, http.StatusOK, map[string]any{
		"facet":       requestedFacet(r),
		"background":  background,
		"page_counts": counts,
		"ok":          true,
		"members":     members,
		"chain":       chain,
		"addable":     addable,
	})
}

// publicTeam is the Team page's record with "Show private" off. Team shows
// roles in sprints, not tasks: a member's private sprint is left out and so
// is every role of a private sprint. Whatever is written about a member's
// work (task, story id, progress) is left out for EVERY task, public or
// not: the record does not tie a task's text to a story, so none of it can
// be shown as public. Members themselves stay, and a member keeps its
// public sprint role beside a private one. uuids are the cards' uuids
// by number: a mark counts only for the card it was made for.
func publicTeam(members []teamMemberView, chain []teamChainRow, marks *weave.SprintVisibility, uuids map[int64]string) ([]teamMemberView, []teamChainRow) {
	shown := func(sprint int64) int64 {
		if marks.SprintPublic(sprint, uuids[sprint]) {
			return sprint
		}
		return 0
	}
	for i := range members {
		m := &members[i]
		// What a member works on is free text about any work.
		m.Todo, m.Task, m.Window, m.StopReason, m.Progress = "", "", "", "", ""
		m.Sprint, m.StopSprint = shown(m.Sprint), shown(m.StopSprint)
	}
	kept := make([]teamChainRow, 0, len(chain))
	for _, row := range chain {
		if row.Sprint != 0 && shown(row.Sprint) == 0 {
			continue // a role of a private sprint: its manager, its workers
		}
		row.Task = ""
		kept = append(kept, row)
	}
	return members, kept
}

func decodeTeamName(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Name string `json:"name"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, teamMaxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.Decode(new(any)) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "Could not read your choice.",
		})
		return "", false
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "Choose a member first.",
		})
		return "", false
	}
	return name, true
}

func (s *server) handleTeamAdd(w http.ResponseWriter, r *http.Request) {
	if !s.teamGate(w, r, true) {
		return
	}
	audit := beginPhoneAction(r, "add")
	defer audit.record()
	w.Header().Set("Cache-Control", "private, no-store")
	name, ok := decodeTeamName(w, r)
	if !ok {
		return
	}
	_, addable, err := team.TeamMemberList()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "Could not load your team right now."})
		return
	}
	var match *team.AssistantCandidate
	for i := range addable {
		if addable[i].Name == name {
			match = &addable[i]
			break
		}
	}
	if match == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "That member is not available to add."})
		return
	}
	p, err := teamPoolOpen(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "Could not open your team right now."})
		return
	}
	audit.member = name
	if !s.authorizePhoneAction(w, r, audit) {
		return
	}
	if _, err := p.Bind(r.Context(), match.Name); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Could not add " + match.Nick + " right now."})
		return
	}
	audit.outcome = "ok"
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"name":    match.Name,
		"nick":    match.Nick,
		"message": match.Nick + " was added to your team.",
	})
}

func (s *server) handleTeamStop(w http.ResponseWriter, r *http.Request) {
	if !s.teamGate(w, r, true) {
		return
	}
	audit := beginPhoneAction(r, "stop")
	defer audit.record()
	w.Header().Set("Cache-Control", "private, no-store")
	name, ok := decodeTeamName(w, r)
	if !ok {
		return
	}
	current, _, err := team.TeamMemberList()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "Could not load your team right now."})
		return
	}
	nick := ""
	for _, m := range current {
		if m.Bench && m.Name == name {
			nick = m.Nick
			if nick == "" {
				nick = m.Name
			}
			break
		}
	}
	if nick == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "That member is not on your team."})
		return
	}
	p, err := teamPoolOpen(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "Could not stop right now."})
		return
	}
	audit.member = name
	if !s.authorizePhoneAction(w, r, audit) {
		return
	}
	if _, err := p.StopMember(r.Context(), name); err != nil {
		msg := "Could not stop " + nick + ". Try again in a moment."
		if errors.Is(err, agentpool.ErrNotWorking) {
			msg = nick + " is not working right now."
		}
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": msg})
		return
	}
	audit.outcome = "ok"
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"name":    name,
		"nick":    nick,
		"message": nick + " was stopped.",
	})
}

func (s *server) handleTeamRemove(w http.ResponseWriter, r *http.Request) {
	if !s.teamGate(w, r, true) {
		return
	}
	audit := beginPhoneAction(r, "remove")
	defer audit.record()
	w.Header().Set("Cache-Control", "private, no-store")
	name, ok := decodeTeamName(w, r)
	if !ok {
		return
	}
	current, _, err := team.TeamMemberList()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "Could not load your team right now."})
		return
	}
	nick := ""
	for _, m := range current {
		if m.Bench && m.Name == name {
			nick = m.Nick
			if nick == "" {
				nick = m.Name
			}
			break
		}
	}
	if nick == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "That member is not on your team."})
		return
	}
	p, err := teamPoolOpen(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "Could not remove right now."})
		return
	}
	audit.member = name
	if !s.authorizePhoneAction(w, r, audit) {
		return
	}
	if _, err := p.Unbind(r.Context(), name); err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "Stop " + nick + " before removing them."})
		return
	}
	audit.outcome = "ok"
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"name":    name,
		"nick":    nick,
		"message": nick + " was removed from your team.",
	})
}

// Only a signed-in local terminal viewer can read this launch's last lines.
func memberPreview(key string) string {
	cards, _ := room.PeekMembers()
	for _, c := range cards {
		if team.WindowKey(c) != key || !terminalAccess(c).Watch {
			continue
		}
		tail, err := agentpty.ReadWaitTail(c.LogPath)
		if err != nil {
			return ""
		}
		// One screen for the check and the preview: text that was painted over
		// must not come back in the preview.
		tail = agentpty.WaitScreen(tail, c.Cols, c.Rows)
		p, ok := agentpty.ParseWait(tail)
		if ok && (p.Sensitive || p.Kind == agentpty.WaitKindSignIn) {
			return "Sign in at the terminal."
		}
		if p.Sensitive {
			return ""
		}
		lines := strings.Split(strings.TrimSpace(agentpty.ScreenText(tail)), "\n")
		preview := strings.Join(lines[max(0, len(lines)-6):], "\n")
		if agentpty.HasSensitiveWaitLine(preview) {
			return ""
		}
		text := []rune(preview)
		return string(text[max(0, len(text)-800):])
	}
	return ""
}
