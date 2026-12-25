// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/weave"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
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
	seats, err := meet.TodaySeats()
	if err != nil {
		writeJSON(w, 503, map[string]any{"error": "Cannot load seats. Check bashy team show --json"})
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
		if m.Today != nil {
			item["seat"] = m.Today.Seat
			item["delivery"] = m.Today.Detail
		}
		if m.Role == "owner" {
			item["speaker"] = "You"
			item["text"] = m.Text
		} else {
			item["speaker"] = team.AssistantDisplayName(m.Speaker)
			if m.Role == "agent" || m.Today != nil && m.Today.Seat != "assistant" {
				item["speaker"] = m.Speaker
			}
			if m.Status == "error" {
				item["text"] = meet.TodayFailure(m.Text)
			} else {
				item["text"] = m.Text
			}
		}
		out = append(out, item)
	}
	owner, _ := s.boardAnswerer(r)
	status := ""
	if working {
		status = "Assistant is answering…"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"room": roomID, "seats": seats, "can_start": owner != "",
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
	var body struct {
		Text string `json:"text"`
		Seat string `json:"seat"`
		ID   string `json:"id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, todayChatMaxBody))
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(body.Text) == "" {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "Enter a message of up to 32 KiB and try again."})
		return
	}
	receipt, err := meet.TodaySend(s.opts.Ctx, human, body.Seat, body.ID, body.Text)
	if errors.Is(err, meet.ErrTodaySeat) {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "Check the message size and select a current seat.", "next": "bashy meet dm assistant seats --json"})
		return
	}
	if err != nil {
		holder, _ := team.CurrentAssistant()
		missing := holder == "" && (body.Seat == "" || body.Seat == "assistant")
		writeJSON(w, 503, map[string]any{"ok": false, "needs_assistant": missing, "error": "Could not confirm delivery. Check the chat before retrying.", "next": "bashy meet dm assistant read --json"})
		return
	}
	writeJSON(w, 202, map[string]any{"ok": true, "id": receipt.ID, "status": receipt.Status, "detail": receipt.Detail, "working": receipt.Status == "sent"})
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

func (s *server) handleTodaySession(w http.ResponseWriter, r *http.Request) {
	if !s.teamGate(w, r, true) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	var in struct {
		Name, Task, Project string
		Unattended          bool
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, teamMaxBody))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(in.Task) == "" || len([]rune(in.Task)) > 140 {
		writeJSON(w, 400, map[string]any{"error": "Choose a member and describe the work in up to 140 characters."})
		return
	}
	var repo string
	for _, pr := range todayProjects() {
		if pr.ID == in.Project {
			repo = pr.path
			break
		}
	}
	if repo == "" {
		writeJSON(w, 400, map[string]any{"error": projectHelp})
		return
	}
	p, err := teamPoolOpen(r.Context())
	if err == nil {
		var enabled []string
		enabled, _, err = p.Inventory()
		if err == nil {
			for _, name := range enabled {
				if name != in.Name {
					continue
				}
				_, err = p.LeaseForOwner(r.Context(), agentpool.Request{Repo: repo, Role: "worker", Task: in.Task, Member: name}, in.Unattended)
				if err == nil {
					writeJSON(w, 201, map[string]any{"ok": true, "seat": "member:" + name})
					return
				}
				break
			}
		}
	}
	if err != nil {
		writeJSON(w, 503, map[string]any{"error": "Session did not start. Check capacity and prompts with bashy fleet pool status."})
		return
	}
	writeJSON(w, 400, map[string]any{"error": "Choose an available member from Team."})
}

const projectHelp = "Choose a project. To add one, run bashy sprint track N from its Git checkout."

type todayProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	path string
}

func todayProjects() []todayProject {
	roots := weave.TodayProjects()
	out := make([]todayProject, 0, len(roots))
	counts := map[string]int{}
	for _, root := range roots {
		counts[filepath.Base(root)]++
	}
	for _, root := range roots {
		name := filepath.Base(root)
		id := fmt.Sprintf("%x", sha256.Sum256([]byte(root)))
		if counts[name] > 1 {
			name += " · " + filepath.Base(filepath.Dir(root)) + " · " + id[:6]
		}
		out = append(out, todayProject{id, name, root})
	}
	return out
}
func (s *server) handleTodayProjects(w http.ResponseWriter, r *http.Request) {
	if !s.teamGate(w, r, false) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, 200, todayProjects())
}
