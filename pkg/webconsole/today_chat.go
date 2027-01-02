// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/hostauth"
	"github.com/qiangli/yoke/pkg/hostguard"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/resources"
	"github.com/qiangli/yoke/pkg/src/home"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamctl"
	"github.com/qiangli/yoke/pkg/weave"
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
					var principal string
					if s.pairing != nil {
						if st, err := s.pairing.load(); err == nil {
							if d, live := st.findDevice(deviceID, time.Now()); live && d.Peer == nil {
								scopes = d.Scope
								principal = d.Principal
							}
						}
					}
					if err := checkChatDeviceScope(r, scopes, write); err != nil {
						writeJSON(w, http.StatusForbidden, map[string]any{
							"ok":    false,
							"error": "This device does not have permission for Brief chat.",
							"next":  "bashy app pair list",
						})
						return "", false
					}
					if principal != "" && !hostauth.SameUser(principal, currentOSUser()) {
						return principal, true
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
	user, _ := s.userOf(r)
	_, _, device := splitDeviceSubject(user)
	if todayDevice(r) != "" || device {
		_, canStart := s.livePhoneDevice(r, true, true)
		view["can_start"] = canStart
		var live []meet.TodaySeat
		seats, _ := view["seats"].([]meet.TodaySeat)
		for _, seat := range seats {
			if seat.CanReceiveNow() {
				live = append(live, seat)
			}
		}
		view["seats"], view["phone"], view["needs_assistant"] = live, true, false
	}
	// The page draws conversations, groups and rename from these two, the
	// one decision (A-267); it never guesses from the device.
	_, view["chat_read"] = s.chatAccess(r, false)
	_, view["chat_write"] = s.chatAccess(r, true)
	_, phoneWatch := s.phoneViewer(r, false)
	if d, ok := pairedDevice(r); ok && !s.scopeAllows(d.Scope, "/api/today/terminal") {
		view["terminal_needs_permission"] = true
	}
	if phoneWatch || s.localViewer(r, false) {
		view["can_terminal"] = true
		seats, _ := view["seats"].([]meet.TodaySeat)
		rows := make([]terminalSeat, len(seats))
		for i, seat := range seats {
			rows[i].TodaySeat = seat
			if seat.SessionKey != "" {
				rows[i].Terminal = terminalAccess(seat.Window())
			}
		}
		view["seats"] = rows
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
	send := func(ctx context.Context, human, seat, id, text string) (meet.TodayReceipt, error) {
		return meet.TodaySendWithLauncher(ctx, human, seat, id, text, startBriefAssistant)
	}
	user, _ := s.userOf(r)
	_, _, device := splitDeviceSubject(user)
	if device && body.Seat == "" {
		writeJSON(w, 403, map[string]any{"error": "Choose a running agent."})
		return
	}
	phone := todayDevice(r) != "" || device && body.Seat == "assistant"
	if phone {
		if r.Header.Get("Origin") == "" {
			writeJSON(w, 403, map[string]any{"error": "Choose a running agent."})
			return
		}
		send = meet.TodayPhoneSend
	}
	receipt, err := send(s.opts.Ctx, human, body.Seat, body.ID, body.Text)
	var reason meet.AssistantUnavailable
	if errors.As(err, &reason) {
		code := http.StatusConflict
		if phone {
			code = http.StatusForbidden
		}
		writeJSON(w, code, map[string]any{"ok": false, "error": reason.Error()})
		return
	}
	if errors.Is(err, meet.ErrTodaySeat) {
		if phone {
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

// startAssistantSignIn opens the vendor's own browser sign-in for the
// assistant's tool on this computer. The sign-in stays between the person, the
// browser and the vendor: nothing is read from it. A var so tests start nothing.
var startAssistantSignIn = func(bin string, args []string) error {
	cmd := exec.Command(bin, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	timer := time.AfterFunc(10*time.Minute, func() { _ = cmd.Process.Kill() })
	go func() { _ = cmd.Wait(); timer.Stop() }()
	return nil
}

func (s *server) handleTodayChatAssistantSignIn(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.todayChatGate(w, r, true); !ok {
		return
	}
	// The browser opens on this computer, so only the person at it may ask.
	if human, why := s.boardAnswerer(r); human == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false,
			"error": "Sign in on your computer: open Brief there and choose Sign in.", "next": why})
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	holder, name := team.CurrentAssistant()
	cat := fleet.New()
	a, _ := cat.Agent(holder)
	tool, ok := cat.Tool(a.Tool)
	args := strings.Fields(tool.CLI.Launch.Auth.SignInExec)
	bin, cached := fleet.ManagedCached(tool)
	if !cached {
		bin = chat.ResolveToolBinary(tool.CLI.Binary)
	}
	if !ok || len(args) == 0 || bin == "" {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false,
			"error": name + " has no sign-in this page can open. Choose another assistant, or sign in to its app on your computer.",
			"next":  "bashy team assign assistant --to NAME"})
		return
	}
	if err := startAssistantSignIn(bin, args); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false,
			"error": "Could not open the sign-in page on your computer. Try again.", "next": "bashy agent verify " + holder})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "message": "Finish signing in in the browser on your computer, then try again."})
}

var weaveTodaySprints = weave.TodaySprints

func (s *server) handleTodaySession(w http.ResponseWriter, r *http.Request) {
	if !s.teamGate(w, r, true) {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	audit := beginPhoneAction(r, "start")
	defer audit.record()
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
	phone, isPhone := audit.device, audit.paired
	if isPhone {
		if in.Unattended {
			audit.outcome = "refused_unattended"
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "A phone cannot start an agent that works without asking you first."})
			return
		}
		if strings.TrimSpace(in.Project) != "" {
			audit.outcome = "refused_folder"
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "A phone chooses a sprint, not a folder. Leave the folder out, or pick an open sprint."})
			return
		}
		if !phoneRequestIDPattern.MatchString(in.RequestID) {
			audit.outcome = "refused_request_id"
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Missing or invalid request id. Reload and try again."})
			return
		}
	}
	var repo, intro string
	var sprint int64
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
			sprint = card.Number
			intro = fmt.Sprintf("Sprint %d · %s\nRead the card with bashy sprint show %d.\n\n", card.Number, cardText(card.Title), card.Number)
			break
		}
		if repo == "" {
			writeJSON(w, 400, map[string]any{"error": "That sprint is no longer open. Choose another sprint."})
			return
		}
	} else {
		// A chat needs no sprint. Only the owner here may name a folder (a
		// phone's was refused above); otherwise the first one offered is used.
		for _, pr := range todayProjects(todayFolders()) {
			if pr.ID == in.Project || in.Project == "" {
				repo = pr.path
				break
			}
		}
		if repo == "" && in.Project == "" {
			// No project on this computer: a private folder of bashy's own,
			// never the person's home.
			own := filepath.Join(home.Home(), "today", "work")
			if err := os.MkdirAll(own, 0o700); err != nil {
				log.Print("webconsole: could not create the Brief work folder: ", err)
				writeJSON(w, 503, map[string]any{"error": "Could not prepare a work folder. Check free disk space, or choose a sprint."})
				return
			}
			repo = own
		}
		if repo == "" {
			writeJSON(w, 400, map[string]any{"error": projectHelp})
			return
		}
	}

	var result phoneStartOutcome
	if isPhone {
		fl, owner := s.phoneStarts.claim(phone.ID, in.RequestID)
		if fl == nil {
			writeJSON(w, 429, map[string]any{"error": "Too many starts in progress."})
			return
		}
		if !owner {
			select {
			case <-r.Context().Done():
				return
			case <-fl.done:
			}
			if _, ok := s.livePhoneDevice(r, true, true); !ok {
				http.Error(w, "Team request refused", 403)
				return
			}
			audit.outcome = "repeat"
			writeJSON(w, fl.res.status, fl.res.body)
			return
		}
		defer func() { s.phoneStarts.release(phone.ID, in.RequestID, fl, result.status == 201, result) }()
	}
	reply := func(status int, outcome string, body map[string]any) {
		if isPhone {
			result = phoneStartOutcome{status: status, body: body}
			audit.outcome = outcome
		}
		writeJSON(w, status, body)
	}
	p, err := teamPoolOpen(r.Context())
	if err == nil {
		var enabled []string
		enabled, _, err = p.Inventory()
		if err == nil && !slices.Contains(enabled, in.Name) {
			reply(400, "refused_unknown_member", map[string]any{"error": "Choose an available member from Team."})
			return
		}
	}
	if err == nil {
		if isPhone {
			audit.member = in.Name
			if msg, ok := s.phoneStarts.reserveStart(); !ok {
				reply(429, "refused_rate_limit", map[string]any{"error": msg})
				return
			}
			defer func() { s.phoneStarts.finishStart(result.status == 201) }()
			if !s.authorizePhoneAction(w, r, audit) {
				result = phoneStartOutcome{status: 403, body: map[string]any{"error": "Team request refused"}}
				return
			}
		}
		// A phone may sleep while the agent starts. Only detach after authorization.
		ctx := r.Context()
		if isPhone {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
			defer cancel()
		}
		var session agentpool.Session
		session, err = p.LeaseForOwner(ctx, agentpool.Request{Repo: repo, Role: "worker", Task: in.Task, Member: in.Name, Sprint: sprint}, in.Unattended)
		if isPhone && err == nil {
			if _, ok := s.livePhoneDevice(r, true, true); !ok {
				// Release by lease, never by name. A replacement belongs to a different request.
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
				defer cancel()
				if p.Release(cleanup, session.Lease) != nil {
					log.Print("webconsole: could not release a revoked phone start")
					reply(503, "release_failed", map[string]any{"error": "Phone access ended. Check the agent on your computer."})
					return
				}
				reply(403, "refused_revoked", map[string]any{"error": "Phone access ended during startup."})
				return
			}
		}
	}
	if err != nil {
		// Pool diagnostics can include private paths and command lines.
		msg := "The agent could not start. Check for prompts or busy agents on your computer, then try again."
		switch {
		case errors.Is(err, resources.ErrChatPreparation):
			msg = "Your computer could not prepare the chat helper. Try again. If this keeps happening, check the installation on your computer."
		case errors.Is(err, context.DeadlineExceeded):
			msg = "The agent took too long to get ready. Check your computer for a sign-in prompt, then try again."
		case strings.Contains(err.Error(), "requires folder trust"):
			msg = "The agent needs permission to use this folder. Review the folder on your computer, then try again."
		case strings.Contains(err.Error(), "capacity"), strings.Contains(err.Error(), "already leased"):
			msg = "The agent is busy or there is no room for another session. Wait for a session to finish or choose another agent."
		case strings.Contains(err.Error(), "exited before readiness"):
			msg = "The agent closed before it was ready. Check that it opens on your computer, then try again."
		}
		reply(503, "error", map[string]any{"error": msg})
		return
	}
	body := map[string]any{"ok": true, "seat": "member:" + in.Name, "intro": intro}
	if !isPhone {
		body["folder"] = folderID(repo)
	}
	reply(201, "ok", body)
}

// Card prose can itself mention private checkout paths.
var cardPath = regexp.MustCompile(`(^|[[:space:](="'\[])([A-Za-z]:[\\/]|/)[^[:space:]]+`)

func cardText(s string) string {
	return cardPath.ReplaceAllString(s, "${1}[folder]")
}

// todayFolders lists the folders offered for work without a sprint.
var todayFolders = weave.TodayProjects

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
		// strip to open sprint number, title and id ONLY (no folders/paths/goals).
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

var restoreBriefAssistant = teamctl.StartSavedForBrief

func startBriefAssistant(ctx context.Context, name string) (string, error) {
	restored, err := restoreBriefAssistant(ctx, name)
	if err != nil {
		return "", err
	}
	if restored {
		seats, err := meet.TodaySeats()
		if err != nil {
			return "", err
		}
		if !seats[0].CanReceiveNow() {
			return "", meet.ErrTodaySeat
		}
		return seats[0].Window().ID, nil
	}
	p, err := teamPoolOpen(ctx)
	if err != nil {
		return "", err
	}
	enabled, _, err := p.Inventory()
	if err != nil {
		return "", err
	}
	if !slices.Contains(enabled, name) {
		return "", meet.ErrTodaySeat
	}
	repo := filepath.Join(home.Home(), "today", "work")
	if err := os.MkdirAll(repo, 0700); err != nil {
		return "", err
	}
	session, err := p.LeaseForOwner(ctx, agentpool.Request{Repo: repo, Role: "worker", Member: name, Task: "Answer the owner in Brief chat"}, false)
	return session.ID, err
}

func (s *server) handleTodayStop(w http.ResponseWriter, r *http.Request) {
	human, ok := s.todayChatGate(w, r, true)
	if !ok {
		return
	}
	if _, ok := s.teamRoleOwner(w, r, true); !ok {
		return
	}
	var body struct{ ID, Window string }
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF || body.ID == "" || body.Window == "" {
		writeJSON(w, 400, map[string]any{"error": "Choose a running answer."})
		return
	}
	if err := meet.StopAssistantAnswer(human, body.ID, body.Window); err != nil {
		writeJSON(w, 409, map[string]any{"error": "Could not stop this answer. Check the current session."})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
