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
	"regexp"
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

	if !s.consoleHostAllowed(r) {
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
	view, err := meet.TodayView(human)
	if err != nil {
		writeJSON(w, 503, map[string]any{"error": "Assistant is not ready right now.", "next": "bashy meet dm assistant read --json"})
		return
	}
	owner, _ := s.boardAnswerer(r)
	view["can_start"] = owner != ""
	if todayDevice(r) != "" {
		var live []meet.TodaySeat
		seats, _ := view["seats"].([]meet.TodaySeat)
		for _, seat := range seats {
			if seat.CanReceiveNow() {
				live = append(live, seat)
			}
		}
		view["seats"], view["phone"], view["needs_assistant"] = live, true, false
	}
	writeJSON(w, http.StatusOK, view)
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
	send := meet.TodaySend
	user, _ := s.userOf(r)
	if _, _, device := splitDeviceSubject(user); device && (body.Seat == "" || body.Seat == "assistant") {
		writeJSON(w, 403, map[string]any{"error": "Choose a running agent."})
		return
	}
	if todayDevice(r) != "" {
		if r.Header.Get("Origin") == "" {
			writeJSON(w, 403, map[string]any{"error": "Choose a running agent."})
			return
		}
		send = meet.TodayPhoneSend
	}
	receipt, err := send(s.opts.Ctx, human, body.Seat, body.ID, body.Text)
	if errors.Is(err, meet.ErrTodaySeat) {
		if todayDevice(r) != "" {
			writeJSON(w, 403, map[string]any{"error": "Choose a running agent."})
			return
		}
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
	chosen, err := meet.AssignTodayAssistant(human, body.Name)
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

var weaveTodaySprints = weave.TodaySprints

func (s *server) handleTodaySession(w http.ResponseWriter, r *http.Request) {
	if !s.teamGate(w, r, true) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	var in struct {
		Name, Task, Project, Sprint string
		RequestID                   string `json:"request_id"`
		Unattended                  bool
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, teamMaxBody))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(in.Task) == "" || len([]rune(in.Task)) > 140 {
		writeJSON(w, 400, map[string]any{"error": "Choose a member and describe the work in up to 140 characters."})
		return
	}
	phone, isPhone := pairedDevice(r)
	if isPhone {
		if in.Unattended {
			auditPhoneTeam("start", phone, "refused_unattended", in.Name)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "A phone cannot start an agent that works without asking you first."})
			return
		}
		if strings.TrimSpace(in.Project) != "" {
			auditPhoneTeam("start", phone, "refused_folder", in.Name)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "A phone chooses a sprint, not a folder. Pick an open sprint."})
			return
		}
		if !phoneRequestIDPattern.MatchString(in.RequestID) {
			auditPhoneTeam("start", phone, "refused_request_id", in.Name)
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Missing or invalid request id. Reload and try again."})
			return
		}
	}
	var repo, intro string
	if in.Sprint != "" {
		cards, err := weaveTodaySprints()
		if err != nil || in.Project != "" {
			writeJSON(w, 400, map[string]any{"error": "Choose one open sprint."})
			return
		}
		for _, card := range cards {
			if card.UUID != in.Sprint {
				continue
			}
			if card.Root == "" {
				writeJSON(w, 400, map[string]any{"error": "This sprint’s folder is missing. Check the folder or choose another sprint."})
				return
			}
			repo = card.Root
			intro = fmt.Sprintf("Sprint %d · %s\nRead the card with bashy sprint show %d.\n\n", card.Number, cardText(card.Title), card.Number)
			break
		}
		if repo == "" {
			writeJSON(w, 400, map[string]any{"error": "That sprint is no longer open. Choose another sprint."})
			return
		}
	} else {
		if isPhone {
			auditPhoneTeam("start", phone, "refused_no_sprint", in.Name)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "A phone chooses a sprint, not a folder. Pick an open sprint."})
			return
		}
		for _, pr := range todayProjects(weave.TodayProjects()) {
			if pr.ID == in.Project {
				repo = pr.path
				break
			}
		}
		if repo == "" {
			writeJSON(w, 400, map[string]any{"error": projectHelp})
			return
		}
	}

	var flight *phoneStartFlight
	if isPhone {
		_, fl, owner := s.phoneStarts.claim(phone.ID, in.RequestID)
		if !owner {
			<-fl.done
			if fl.ok {
				writeJSON(w, fl.res.status, fl.res.body)
				return
			}
			writeJSON(w, http.StatusConflict, map[string]any{"error": "The earlier start did not finish. Try again."})
			return
		}
		flight = fl
		released := false
		defer func() {
			if !released {
				s.phoneStarts.release(phone.ID, in.RequestID, flight, false, phoneStartOutcome{})
			}
		}()
		if msg, ok := s.phoneStarts.checkGlobalLimit(); !ok {
			auditPhoneTeam("start", phone, "refused_rate_limit", in.Name)
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": msg})
			return
		}
		if phoneBeforeActionHook != nil {
			phoneBeforeActionHook("start")
		}
		live, ok := s.livePhoneDevice(r, true, true)
		if !ok {
			auditPhoneTeam("start", phone, "refused_revoked", in.Name)
			http.Error(w, "Team request refused", http.StatusForbidden)
			return
		}
		phone = live
		p, err := teamPoolOpen(r.Context())
		if err == nil {
			var enabled []string
			enabled, _, err = p.Inventory()
			if err == nil {
				for _, name := range enabled {
					if name != in.Name {
						continue
					}
					_, err = p.LeaseForOwner(r.Context(), agentpool.Request{Repo: repo, Role: "worker", Task: in.Task, Member: name}, false)
					if err == nil {
						s.phoneStarts.recordGlobalStart()
						res := phoneStartOutcome{status: http.StatusCreated, body: map[string]any{"ok": true, "seat": "member:" + name, "intro": intro, "folder": folderID(repo)}}
						released = true
						s.phoneStarts.release(phone.ID, in.RequestID, flight, true, res)
						auditPhoneTeam("start", phone, "ok", name)
						writeJSON(w, res.status, res.body)
						return
					}
					break
				}
			}
		}
		if err != nil {
			auditPhoneTeam("start", phone, "error", in.Name)
			writeJSON(w, 503, map[string]any{"error": "Session did not start. Check capacity and prompts with bashy fleet pool status."})
			return
		}
		auditPhoneTeam("start", phone, "refused_unknown_member", in.Name)
		writeJSON(w, 400, map[string]any{"error": "Choose an available member from Team."})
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
					writeJSON(w, 201, map[string]any{"ok": true, "seat": "member:" + name, "intro": intro, "folder": folderID(repo)})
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

// Card prose can itself mention private checkout paths.
var cardPath = regexp.MustCompile(`(^|[[:space:](="'\[])([A-Za-z]:[\\/]|/)[^[:space:]]+`)

func cardText(s string) string {
	return cardPath.ReplaceAllString(s, "${1}[folder]")
}

const projectHelp = "Choose an available project folder."

type todayProject struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Number int64  `json:"number,omitempty"`
	Goal   string `json:"goal,omitempty"`
	Main   bool   `json:"main,omitempty"`
	path   string
}

func folderID(root string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(root))) }

func todayProjects(roots []string) []todayProject {
	out := make([]todayProject, 0, len(roots))
	counts := map[string]int{}
	for _, root := range roots {
		counts[filepath.Base(root)]++
	}
	for i, root := range roots {
		name := filepath.Base(root)
		id := folderID(root)
		if counts[name] > 1 {
			name += " · " + filepath.Base(filepath.Dir(root))
		}
		out = append(out, todayProject{ID: id, Name: name, Main: i == 0, path: root})
	}
	return out
}

func (s *server) handleTodayProjects(w http.ResponseWriter, r *http.Request) {
	if !s.teamGate(w, r, false) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	cards, err := weaveTodaySprints()
	if err != nil {
		writeJSON(w, 503, map[string]any{"error": "Could not read the sprint board."})
		return
	}
	if _, paired := pairedDevice(r); paired {
		// Addition A: strip to open sprint number, title and id ONLY (no folders/paths/goals).
		out := make([]map[string]any, 0, len(cards))
		for _, card := range cards {
			out = append(out, map[string]any{
				"id":     card.UUID,
				"name":   cardText(card.Title),
				"number": card.Number,
			})
		}
		writeJSON(w, 200, out)
		return
	}
	out := make([]todayProject, 0, len(cards))
	for _, card := range cards {
		out = append(out, todayProject{ID: card.UUID, Name: cardText(card.Title), Number: card.Number, Goal: cardText(card.Goal)})
	}
	writeJSON(w, 200, append(out, todayProjects(weave.TodayProjectFolders(cards))...))
}

func (s *server) consoleHostAllowed(r *http.Request) bool {
	if hostguard.OwnName(r.Host) {
		return true
	}
	for _, n := range s.opts.Names {
		if strings.EqualFold(strings.TrimSpace(n), strings.TrimSpace(r.Host)) {
			return true
		}
	}
	return false
}
