package webconsole

import (
	"github.com/qiangli/yoke/pkg/board"
	"net/http"
	"time"
)

type dashboardTrip = board.Trip

func (s *server) handleDashboardTrip(w http.ResponseWriter, r *http.Request) {
	if !s.dashboardOwner(w, r) {
		return
	}
	b, _, _ := s.boards.Get(r.Context(), s.opts.Ctx)
	if b != nil && !b.GeneratedAt.IsZero() {
		writeJSON(w, http.StatusOK, b.Trip)
		return
	}
	writeJSON(w, http.StatusOK, board.CollectTrip(r.Context(), b, time.Now()))
}
