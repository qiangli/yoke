package webconsole

import (
	"encoding/json"
	"github.com/qiangli/yoke/pkg/teamctl"
	"io"
	"net/http"
	"slices"
	"strings"
)

var namedAction = teamctl.OwnerAction

func (s *server) handleTeamNamed(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.teamRoleOwner(w, r, true); !ok {
		return
	}
	if !s.localViewer(r, false) || !isJSONContentType(r) {
		http.Error(w, "Local owner required", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	var in struct{ Name, Action string }
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, teamMaxBody))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || !slices.Contains(teamctl.Actions()[in.Name], in.Action) {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "Refresh Team and choose an available action."})
		return
	}
	// Closing the page cannot abandon a countdown midway.
	result, err := namedAction(s.opts.Ctx, in.Action, in.Name)
	if err != nil {
		writeJSON(w, 409, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	lines := result.Messages
	if in.Action == "status" {
		if len(result.Windows) == 0 {
			lines = append(lines, "No open or saved sessions.")
		}
		for _, win := range result.Windows {
			lines = append(lines, strings.TrimSpace(win.Kind+" · "+win.State+" · "+win.Activity+" "+win.Task))
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": strings.Join(lines, " · ")})
}
