// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/meet"
)

// conversationOwner lets the owner through on list, open and rename
// (A-264, A-267): the owner signed in here, or the owner's directly paired
// phone with the chat right (read; rename also needs write). chatAccess is
// the one decision; a visitor, an agent on loopback, another person, a
// device without the right and a relayed request get nothing.
func (s *server) conversationOwner(w http.ResponseWriter, r *http.Request, write bool) (string, bool) {
	owner, ok := s.chatAccess(r, write)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "Only the owner of this computer sees conversations here.",
		})
		return "", false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return owner, true
}

// GET /api/today/conversations: the same record as
// `bashy meet conversations --json`.
func (s *server) handleConversations(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.conversationOwner(w, r, false)
	if !ok {
		return
	}
	list, err := meet.Conversations(owner)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "Conversations could not be read.", "next": "bashy meet conversations"})
		return
	}
	_, canWrite := s.chatAccess(r, true)
	user, _ := s.userOf(r)
	_, _, device := splitDeviceSubject(user)
	phone := todayDevice(r) != "" || device
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "conversations": list, "chat_read": true, "chat_write": canWrite, "phone": phone})
}

// GET /api/today/conversations/open?id=ID checks readership again at open
// and says where the conversation continues. A direct chat also carries its
// own history, so an ended one can be read without a composer.
func (s *server) handleConversationOpen(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.conversationOwner(w, r, false)
	if !ok {
		return
	}
	c, msgs, err := meet.DirectConversationMessages(owner, strings.TrimSpace(r.URL.Query().Get("id")))
	if errors.Is(err, meet.ErrNoConversation) {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "This conversation is not available."})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "The conversation could not be read."})
		return
	}
	body := map[string]any{"ok": true, "conversation": c}
	if c.Kind == "direct" {
		body["messages"] = msgs
	}
	writeJSON(w, http.StatusOK, body)
}

// POST /api/today/conversations/title {"id","title"} sets the owner's local
// title; an empty title restores the automatic one. It changes no message,
// order or ID and sends nothing.
func (s *server) handleConversationTitle(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.conversationOwner(w, r, true)
	if !ok {
		return
	}
	var body struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Send an id and a title."})
		return
	}
	c, err := meet.RenameConversation(owner, strings.TrimSpace(body.ID), body.Title)
	if errors.Is(err, meet.ErrNoConversation) {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "This conversation is not available."})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "The title was not saved. Use at most 80 characters."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "conversation": c})
}

// POST /api/today/conversations/read {"id"} records that the owner opened the
// conversation: it is no longer bold on any of the owner's devices. Reading
// is enough; nothing is sent and no message changes.
func (s *server) handleConversationRead(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.conversationOwner(w, r, false)
	if !ok {
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Send an id."})
		return
	}
	c, err := meet.MarkConversationRead(owner, strings.TrimSpace(body.ID))
	if errors.Is(err, meet.ErrNoConversation) {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "This conversation is not available."})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "The conversation could not be marked read."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "conversation": c})
}
