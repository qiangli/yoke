// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/meet"
)

// The Shape form's "who shapes this" picker. A vendor assistant's own UI
// cannot be framed in the page, so the form does not open one: it hands the
// wish to the agent the person picked, through the app's shape room, and
// shows what became of it. The list is data from the host (pkg/meet): the
// person's own connected assistants, the host's fleet for its operator, and
// the agents the operator published. Identity is the server's session, never
// the request body.

// shapeHandoffParty returns the app's shape room and who the caller is in it.
// The room belongs to the host's person; an operator session is that person.
func (s *server) shapeHandoffParty(w http.ResponseWriter, r *http.Request) (room, member string, ok bool) {
	a, principal, ok := s.shapeCaller(w, r)
	if !ok {
		return "", "", false
	}
	owner := meet.HostHuman()
	member = principal
	if s.operatorSession(r) {
		member = owner
	}
	st, err := meet.ShapeRoom(a.name, owner, member)
	if err != nil {
		http.Error(w, "shape room unavailable: "+err.Error(), http.StatusServiceUnavailable)
		return "", "", false
	}
	return st.ID, member, true
}

func writeShapeHandoff(w http.ResponseWriter, v any, err error) {
	if errors.Is(err, meet.ErrShapeRefused) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "shape hand-off unavailable: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// handleShapeAgents lists who the caller may ask to shape this app.
func (s *server) handleShapeAgents(w http.ResponseWriter, r *http.Request) {
	room, member, ok := s.shapeHandoffParty(w, r)
	if !ok {
		return
	}
	choices, err := meet.ShapeChoices(room, member)
	writeShapeHandoff(w, map[string]any{"room": room, "choices": choices}, err)
}

// handleShapeHandoffCreate posts the wish to the picked agent.
func (s *server) handleShapeHandoffCreate(w http.ResponseWriter, r *http.Request) {
	room, member, ok := s.shapeHandoffParty(w, r)
	if !ok {
		return
	}
	var in struct {
		To      string `json:"to"`
		Request string `json:"request"`
		Page    string `json:"page"`
		Element string `json:"element"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || strings.TrimSpace(in.To) == "" || strings.TrimSpace(in.Request) == "" {
		http.Error(w, `send {"to":"a choice id","request":"the wish","page":"/path"}`, http.StatusBadRequest)
		return
	}
	note := in.Request
	if el := strings.TrimSpace(in.Element); el != "" {
		note += "\n\nelement: " + el
	}
	req, err := meet.ShapeRequestCreate(room, member, in.To, in.Page, r.PathValue("app"), note)
	writeShapeHandoff(w, req, err)
}

// handleShapeHandoff shows one of the caller's requests: open, claimed,
// candidate, approved, denied or expired.
func (s *server) handleShapeHandoff(w http.ResponseWriter, r *http.Request) {
	room, member, ok := s.shapeHandoffParty(w, r)
	if !ok {
		return
	}
	req, err := meet.ShapeRequestGet(room, r.PathValue("id"), meet.ShapeParty{Member: member})
	writeShapeHandoff(w, req, err)
}

// handleShapeHandoffDecide records the person's approval or denial of the
// candidate the agent posted back.
func (s *server) handleShapeHandoffDecide(w http.ResponseWriter, r *http.Request) {
	room, member, ok := s.shapeHandoffParty(w, r)
	if !ok {
		return
	}
	req, err := meet.ShapeRequestDecide(room, r.PathValue("id"), member, r.PathValue("decision") == "approve")
	writeShapeHandoff(w, req, err)
}

func (s *server) registerShapeHandoff(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/shape/{app}/agents", s.handleShapeAgents)
	mux.HandleFunc("POST /api/shape/{app}/handoff", s.handleShapeHandoffCreate)
	mux.HandleFunc("GET /api/shape/{app}/handoff/{id}", s.handleShapeHandoff)
	mux.HandleFunc("POST /api/shape/{app}/handoff/{id}/{decision}", s.handleShapeHandoffDecide)
}
