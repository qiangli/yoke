package webconsole

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/teamctl"
)

var namedAction = teamctl.OwnerAction

type namedProgress struct {
	message  string
	finished time.Time
}

func (s *server) startNamed(name, action string, group *teamctl.GroupOrder) (string, bool) {
	pending := namedProgress{message: map[string]string{"stop": "Stopping…", "start": "Starting…", "restart": "Restarting…", "pause": "Pausing…", "resume": "Resuming…"}[action]}
	if old, loaded := s.namedResults.LoadOrStore(name, pending); loaded {
		if old.(namedProgress).finished.IsZero() || !s.namedResults.CompareAndSwap(name, old, pending) {
			return "An action is already in progress.", false
		}
	}
	run := namedAction
	go func() {
		var result teamctl.Result
		var err error
		if group != nil {
			result, err = teamctl.OwnerGroup(s.opts.Ctx, *group)
		} else {
			result, err = run(s.opts.Ctx, action, name)
		}
		msg := strings.Join(result.Messages, " · ")
		if err != nil {
			if msg != "" {
				msg += " · "
			}
			msg += err.Error()
		}
		if msg == "" {
			msg = "Done."
		}
		s.namedResults.Store(name, namedProgress{message: msg, finished: time.Now()})
	}()
	return pending.message, true
}

func (s *server) handleTeamNamed(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.teamRoleOwner(w, r, true); !ok {
		return
	}
	if !s.localViewer(r, false) || !isJSONContentType(r) {
		http.Error(w, "Local owner required", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	var in struct {
		Name, Action string
		Group        *teamctl.GroupOrder
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, teamMaxBody))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || !slices.Contains(teamctl.Actions()[in.Name], in.Action) {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "Refresh Team and choose an available action."})
		return
	}
	// Closing the page cannot abandon a countdown midway.
	if in.Action != "status" {
		if g := in.Group; g != nil && (g.Name != in.Name || g.Action != in.Action || !slices.Contains(g.Names, in.Name)) {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "Refresh Team and check the names."})
			return
		}
		msg, ok := s.startNamed(in.Name, in.Action, in.Group)
		if !ok {
			writeJSON(w, 409, map[string]any{"ok": false, "error": msg})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "message": msg})
		return
	}
	result, err := namedAction(s.opts.Ctx, in.Action, in.Name)
	if err != nil {
		writeJSON(w, 409, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	lines := result.Messages
	if len(result.Windows) == 0 {
		lines = append(lines, "No open or saved sessions.")
	}
	for _, win := range result.Windows {
		lines = append(lines, strings.TrimSpace(win.Kind+" · "+win.State+" · "+win.Activity+" "+win.Task))
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": strings.Join(lines, " · ")})
}
