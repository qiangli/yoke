// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/resources"
	"github.com/qiangli/yoke/pkg/team"
)

const teamMaxBody = 16 * 1024

// teamPoolOpen opens the local agent pool the same way the command does: with
// the members it can run and the backend that ends their sessions. Tests may
// point it at a fake pool in a sandbox home.
var teamPoolOpen = resources.OpenAgentPool

// teamMemberView is the public Team page record for one member. It carries no
// session token, lease token, model identifier or internal id.
type teamMemberView struct {
	Label        string    `json:"label,omitempty"`
	AgentKey     string    `json:"agent_key"`
	Name         string    `json:"name"`
	Nick         string    `json:"nick"`
	App          string    `json:"app"`
	Working      bool      `json:"working"`
	Task         string    `json:"task,omitempty"`
	Since        time.Time `json:"since,omitzero"`
	StopState    string    `json:"stop_state,omitempty"`
	StopReason   string    `json:"stop_reason,omitempty"`
	StopReset    time.Time `json:"stop_reset,omitzero"`
	StopInferred bool      `json:"stop_inferred,omitempty"`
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
	current, addable, err := team.TeamMemberList()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":    false,
			"error": "Could not load your team right now.",
		})
		return
	}
	members := make([]teamMemberView, 0, len(current))
	seen := map[string]bool{}
	now := time.Now()
	for _, m := range current {
		if !m.Bench || seen[m.Name] {
			continue
		}
		seen[m.Name] = true
		nick := strings.TrimSpace(m.Nick)
		if nick == "" {
			nick = m.Name
		}
		v := teamMemberView{
			Label:    m.Label,
			AgentKey: team.ConversationKey(m.Name),
			Name:     m.Name,
			Nick:     nick,
			App:      team.FriendlyToolName(m.Tool),
			Working:  m.State == "leased",
			Task:     m.Task,
			Since:    m.Since,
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
	if d, paired := pairedDevice(r); paired {
		live, ok := s.livePhoneDevice(r, false, false)
		if !ok {
			http.Error(w, "Team request refused", http.StatusForbidden)
			return
		}
		_ = d
		if !live.TeamWrite {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "members": members, "read_only": true})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "members": members, "addable": addable, "read_only": false, "can_manage": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"members": members,
		"addable": addable,
	})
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
	if phoneBeforeActionHook != nil {
		phoneBeforeActionHook("add")
	}
	if d, paired := pairedDevice(r); paired {
		live, ok := s.livePhoneDevice(r, true, false)
		if !ok {
			auditPhoneTeam("add", d, "refused_revoked", match.Name)
			http.Error(w, "Team request refused", http.StatusForbidden)
			return
		}
		if _, err := p.Bind(r.Context(), match.Name); err != nil {
			auditPhoneTeam("add", live, "error", match.Name)
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Could not add " + match.Nick + " right now."})
			return
		}
		auditPhoneTeam("add", live, "ok", match.Name)
	} else if _, err := p.Bind(r.Context(), match.Name); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Could not add " + match.Nick + " right now."})
		return
	}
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
	if phoneBeforeActionHook != nil {
		phoneBeforeActionHook("stop")
	}
	if d, paired := pairedDevice(r); paired {
		live, ok := s.livePhoneDevice(r, true, false)
		if !ok {
			auditPhoneTeam("stop", d, "refused_revoked", name)
			http.Error(w, "Team request refused", http.StatusForbidden)
			return
		}
		if _, err := p.StopMember(r.Context(), name); err != nil {
			auditPhoneTeam("stop", live, "error", name)
			msg := "Could not stop " + nick + ". Try again in a moment."
			if errors.Is(err, agentpool.ErrNotWorking) {
				msg = nick + " is not working right now."
			}
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": msg})
			return
		}
		auditPhoneTeam("stop", live, "ok", name)
	} else if _, err := p.StopMember(r.Context(), name); err != nil {
		msg := "Could not stop " + nick + ". Try again in a moment."
		if errors.Is(err, agentpool.ErrNotWorking) {
			msg = nick + " is not working right now."
		}
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": msg})
		return
	}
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
	if phoneBeforeActionHook != nil {
		phoneBeforeActionHook("remove")
	}
	if d, paired := pairedDevice(r); paired {
		live, ok := s.livePhoneDevice(r, true, false)
		if !ok {
			auditPhoneTeam("remove", d, "refused_revoked", name)
			http.Error(w, "Team request refused", http.StatusForbidden)
			return
		}
		if _, err := p.Unbind(r.Context(), name); err != nil {
			auditPhoneTeam("remove", live, "error", name)
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "Stop " + nick + " before removing them."})
			return
		}
		auditPhoneTeam("remove", live, "ok", name)
	} else if _, err := p.Unbind(r.Context(), name); err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": "Stop " + nick + " before removing them."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"name":    name,
		"nick":    nick,
		"message": nick + " was removed from your team.",
	})
}
