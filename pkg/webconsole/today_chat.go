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

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/hostguard"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/team"
)

const todayChatMaxBody = 64 * 1024

// todayChatGate enforces every Today chat boundary before any message is read
// or any session/turn is started:
//   - relayed requests are refused (even with grants);
//   - Host must be this computer's name or a configured console Host;
//   - Origin (when present) must match the console's exact scheme, host and port;
//   - paired devices require explicit today.chat.read / today.chat.write scope;
//   - human identity comes from the console's signed-in owner, never the request.
func (s *server) todayChatGate(w http.ResponseWriter, r *http.Request, write bool) (string, bool) {
	if coopauth.ArrivedViaCloud(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "Chat is only available on this computer.",
			"next":  "bashy meet dm assistant read --json",
		})
		return "", false
	}

	hostAllowed := hostguard.OwnName(r.Host)
	if !hostAllowed {
		for _, n := range s.opts.Names {
			if strings.EqualFold(strings.TrimSpace(n), strings.TrimSpace(r.Host)) {
				hostAllowed = true
				break
			}
		}
	}
	if !hostAllowed {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "This address is not this computer's console.",
			"next":  "bashy app",
		})
		return "", false
	}

	if err := checkChatOriginAndHost(r, []string{r.Host}); err != nil || !isSameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "Cross-origin chat request refused.",
			"next":  "bashy app",
		})
		return "", false
	}

	// Paired device sessions require explicit opt-in scopes; default paired
	// devices have neither read nor write, and read never implies write.
	if s.sessions != nil {
		if c, err := r.Cookie(sessionCookie); err == nil {
			if subject, ok := s.sessions.Validate(c.Value); ok {
				if user, deviceID, isDevice := splitDeviceSubject(subject); isDevice {
					var scopes []string
					if s.pairing != nil {
						if st, err := s.pairing.load(); err == nil {
							if d, live := st.findDevice(deviceID, time.Now()); live && d.Peer == nil {
								scopes = d.Scope
							}
						}
					}
					if err := checkChatDeviceScope(r, scopes, write); err != nil {
						writeJSON(w, http.StatusForbidden, map[string]any{
							"ok":    false,
							"error": "This device does not have permission for Today chat.",
							"next":  "bashy app pair list",
						})
						return "", false
					}
					if user == "" {
						user = currentOSUser()
					}
					return user, true
				}
			}
		}
	}

	owner, why := s.boardAnswerer(r)
	if owner == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":               false,
			"sign_in_required": true,
			"sign_in_url":      "login?next=" + url.QueryEscape(todayReturn),
			"error":            "Sign in to chat with your assistant.",
			"next":             why,
		})
		return "", false
	}
	return owner, true
}

func (s *server) handleTodayChatGet(w http.ResponseWriter, r *http.Request) {
	human, ok := s.todayChatGate(w, r, false)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	roomID, msgs, working, err := meet.AssistantChatMessages(human)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":    false,
			"error": "Assistant is not ready right now.",
			"next":  "bashy meet dm assistant read --json",
		})
		return
	}
	holder, displayName := team.CurrentAssistant()
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		item := map[string]any{
			"role":   m.Role,
			"status": m.Status,
			"ts":     m.TS,
		}
		if m.Role == "owner" {
			item["speaker"] = "You"
			item["text"] = m.Text
		} else {
			item["speaker"] = team.AssistantDisplayName(m.Speaker)
			if m.Status == "error" {
				item["text"] = "Your assistant could not answer."
				item["detail"] = m.Text
			} else {
				item["text"] = m.Text
			}
		}
		out = append(out, item)
	}
	status := ""
	if working {
		status = "Assistant is answering…"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"room":            roomID,
		"assistant_name":  displayName,
		"needs_assistant": holder == "",
		"working":         working,
		"status":          status,
		"messages":        out,
	})
}

func (s *server) handleTodayChatPost(w http.ResponseWriter, r *http.Request) {
	human, ok := s.todayChatGate(w, r, true)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	// Always route to the assistant seat; ignore query/fragment/body targets.
	_ = resolveChatTarget(r)

	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, todayChatMaxBody)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "Could not read your message.",
			"next":  `bashy meet dm assistant send "hello" --json`,
		})
		return
	}
	text := strings.TrimSpace(body.Text)
	if text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "Type a message first.",
			"next":  `bashy meet dm assistant send "hello" --json`,
		})
		return
	}

	roomID, _, err := meet.AssistantChatStartTurn(s.opts.Ctx, human, text)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":              false,
			"needs_assistant": true,
			"error":           "Who should be your assistant?",
			"next":            "bashy team assign assistant --to NAME",
		})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":      true,
		"status":  "sent",
		"working": true,
		"room":    roomID,
	})
}

func (s *server) handleTodayChatAssistantOptions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.todayChatGate(w, r, false); !ok {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	current, displayName := team.CurrentAssistant()
	candidates, err := team.AssistantCandidates()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":    false,
			"error": "Could not read your team right now.",
			"next":  "bashy team show --json",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"current":      current,
		"current_name": displayName,
		"candidates":   candidates,
	})
}

func (s *server) handleTodayChatAssistantAssign(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.todayChatGate(w, r, true); !ok {
		return
	}
	// The seat speaks for the person, so only the owner's own sign-in fills
	// it: a paired device that may write in the chat may not.
	human, why := s.boardAnswerer(r)
	if human == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "Only you, signed in on this computer, can choose your assistant.",
			"next":  why,
		})
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, todayChatMaxBody)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "Could not read your choice.",
			"next":  "bashy team assign assistant --to NAME",
		})
		return
	}
	chosen, err := team.AssignAssistant(human, body.Name)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": err.Error(),
			"next":  "bashy team assign assistant --to NAME",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"name":         chosen.Name,
		"display_name": chosen.Nick,
	})
}
