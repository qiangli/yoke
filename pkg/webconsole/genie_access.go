package webconsole

import (
	"net/http"

	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/src"
)

// Only the principal's live app may consume its private notice. In particular
// previews, the launcher and background discovery never mark a feature seen.
func (s *server) handleGenieAccess(w http.ResponseWriter, r *http.Request) {
	a, p, ok := s.shapeCaller(w, r)
	if !ok {
		return
	}
	var in struct {
		Action   string `json:"action"`
		Revision string `json:"revision"`
	}
	if !decodeHistoryBody(w, r, &in) {
		return
	}
	home, e := a.srcHome()
	if e != nil {
		http.Error(w, e.Error(), 503)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if in.Action == "undo" {
		if in.Revision == "" || !state.GeniePending(home, a.name, p) {
			http.Error(w, "reopen the current version", 409)
			return
		}
		if e = a.candidateService().AuthorizeApproval(s.requestShapeCaller(a, r, p), p); e != nil {
			http.Error(w, e.Error(), 403)
			return
		}
		runner, e := restoreRunner(a)
		if e != nil {
			http.Error(w, e.Error(), 503)
			return
		}
		result, e := src.UndoSealed(r.Context(), home, a.name, p, src.RestoreSealedOptions{GenieRevision: in.Revision, Runner: runner, Actor: p})
		if e != nil {
			http.Error(w, e.Error(), 409)
			return
		}
		writeJSON(w, 200, result)
		return
	}
	n, e := state.GenieAccess(home, a.name, p, in.Action, in.Revision)
	if e != nil {
		http.Error(w, e.Error(), 409)
		return
	}
	// Send only the revision to observe use on subsequent opens.
	var revision string
	if in.Action == "open" && a.name == "today" && state.AutoEnabled(home) {
		if st, err := state.OpenAt(home, a.name, p); err == nil {
			if v, err := st.Read(); err == nil && v.Genie != nil && v.ActiveRevision == v.Genie.Revision {
				revision = v.ActiveRevision
			}
		}
	}
	writeJSON(w, 200, map[string]any{"notice": n, "revision": revision})
}
