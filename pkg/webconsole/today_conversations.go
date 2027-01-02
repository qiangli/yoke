// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"errors"
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/hostauth"
	"github.com/qiangli/yoke/pkg/meet"
)

// conversationOwner lets exactly the signed-in owner of this computer
// through (A-264). Every Today chat boundary applies first: no relay, the
// console's own Host and Origin, device scopes. Then only the owner's own
// sign-in counts: a paired device, a visitor, an agent on loopback and
// another person's session get nothing, on list, open and rename alike.
func (s *server) conversationOwner(w http.ResponseWriter, r *http.Request, write bool) (string, bool) {
	human, ok := s.todayChatGate(w, r, write)
	if !ok {
		return "", false
	}
	owner, _ := s.boardAnswerer(r)
	if owner == "" || !hostauth.SameUser(human, owner) {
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
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "conversations": list})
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
