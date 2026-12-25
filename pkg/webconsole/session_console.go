package webconsole

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
)

// A stale drawer must never be redirected to another session by nickname
// or prefix matching, even if that match is now unique.
func (s *server) dashboardSession(w http.ResponseWriter, r *http.Request) (room.Card, bool) {
	if !s.dashboardOwner(w, r) {
		return room.Card{}, false
	}
	id := r.PathValue("id")
	card, ok, err := room.Find(id)
	if err != nil || !ok || card.ID != id {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session unavailable, refresh with bashy chat sessions"})
		return room.Card{}, false
	}
	return card, true
}

func (s *server) handleSessionConsole(w http.ResponseWriter, r *http.Request) {
	if card, ok := s.dashboardSession(w, r); ok {
		meet.StreamConsole(w, r, card)
	}
}

func (s *server) handleSessionSteer(w http.ResponseWriter, r *http.Request) {
	card, ok := s.dashboardSession(w, r)
	if !ok {
		return
	}
	var in struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil || strings.TrimSpace(in.Text) == "" || strings.ContainsAny(in.Text, "\x00\x1b") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "send a line of text with bashy chat steer ID TEXT"})
		return
	}
	rec, err := chat.SteerAsPerson(card, currentOSUser(), in.Text)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *server) handleSessionInterrupt(w http.ResponseWriter, r *http.Request) {
	card, ok := s.dashboardSession(w, r)
	if !ok {
		return
	}
	if err := chat.InterruptAsPerson(card, currentOSUser()); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": card.ID, "sent": "ESC"})
}
