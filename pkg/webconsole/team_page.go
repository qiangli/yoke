// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/team"
)

const teamMaxBody = 16 * 1024

// teamPoolOpen opens the local agent pool. Tests may override it to point at
// a fake pool backend in a sandbox home.
var teamPoolOpen = func() (*agentpool.Pool, error) {
	dir, err := agentpool.DefaultDir()
	if err != nil {
		return nil, err
	}
	return &agentpool.Pool{Dir: dir}, nil
}

// teamMemberView is the public Team page record for one member. It carries no
// session token, lease token, model name or internal id.
type teamMemberView struct {
	Name    string    `json:"name"`
	Nick    string    `json:"nick"`
	App     string    `json:"app"`
	Working bool      `json:"working"`
	Task    string    `json:"task,omitempty"`
	Since   time.Time `json:"since,omitzero"`
}

func (s *server) teamGate(w http.ResponseWriter, r *http.Request, write bool) (string, bool) {
	// Reuse the exact same owner, Host, exact Origin, no-relay and paired-device
	// scope checks as Today chat. Paired devices have neither team read nor write
	// by default.
	human, ok := s.todayChatGate(w, r, write)
	if !ok {
		return "", false
	}
	return human, true
}

func (s *server) handleTeamPage(w http.ResponseWriter, r *http.Request) {
	s.servePageFile(w, r, "team.html")
}

func (s *server) handleTeamGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.teamGate(w, r, false); !ok {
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
	for _, m := range current {
		if !m.Bench || seen[m.Name] {
			continue
		}
		seen[m.Name] = true
		nick := strings.TrimSpace(m.Nick)
		if nick == "" {
			nick = m.Name
		}
		members = append(members, teamMemberView{
			Name:    m.Name,
			Nick:    nick,
			App:     team.FriendlyToolName(m.Tool),
			Working: m.State == "leased",
			Task:    m.Task,
			Since:   m.Since,
		})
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
	if err := json.NewDecoder(io.LimitReader(r.Body, teamMaxBody)).Decode(&body); err != nil {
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
	if _, ok := s.teamGate(w, r, true); !ok {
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
	p, err := teamPoolOpen()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "Could not open your team right now."})
		return
	}
	if _, err := p.Bind(r.Context(), match.Name); err != nil {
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
	if _, ok := s.teamGate(w, r, true); !ok {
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
	p, err := teamPoolOpen()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "Could not stop right now."})
		return
	}
	if _, err := p.StopMember(r.Context(), name); err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": nick + " is not working right now."})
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
	if _, ok := s.teamGate(w, r, true); !ok {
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
	p, err := teamPoolOpen()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "Could not remove right now."})
		return
	}
	if _, err := p.Unbind(r.Context(), name); err != nil {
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

// teamSignInURL returns the console sign-in URL that comes back to /team/.
func teamSignInURL() string {
	return "login?next=" + url.QueryEscape(teamReturn)
}
