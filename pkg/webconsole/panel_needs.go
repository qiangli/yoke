// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/hostauth"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/qiangli/yoke/pkg/weave"
)

// needsSummary is the board's ONE Needs-you box: how many things wait on the
// person, the worst severity (red | amber | grey | none), and one line. It is
// the `needs` of `bashy sprint agenda --json` without its items; the list is
// drawn in the planning panel, not on the overview.
type needsSummary struct {
	Count      int    `json:"count"`
	Severity   string `json:"severity"`
	Line       string `json:"line"`
	BySeverity struct {
		Red   int `json:"red"`
		Amber int `json:"amber"`
		Grey  int `json:"grey"`
	} `json:"by_severity"`
	// Approvals and NewestApproval are the record's requests waiting on the
	// person: the box states them ahead of the mixed total.
	Approvals      int `json:"approvals"`
	NewestApproval *struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"newest_approval,omitempty"`
}

// agendaTTL bounds how stale the agenda record may be. Short: an answered
// request must leave the box promptly, and an answer clears it at once.
const agendaTTL = 5 * time.Second

// agendaRecord returns the agenda record, read at most once per agendaTTL.
func (c *boardCache) agendaRecord(now time.Time) ([]byte, error) {
	c.agendaMu.Lock()
	defer c.agendaMu.Unlock()
	if c.agenda != nil && now.Sub(c.agendaAt) < agendaTTL {
		return c.agenda, nil
	}
	raw, err := weave.AgendaJSON(now)
	if err != nil {
		return nil, err
	}
	c.agenda, c.agendaAt = raw, now
	return raw, nil
}

func (c *boardCache) forgetAgenda() {
	c.agendaMu.Lock()
	c.agenda = nil
	c.agendaMu.Unlock()
}

// handleBoardAgenda serves GET /api/sprint/agenda: the whole agenda record
// (open sprints, backlog groups, duplicates, stale items) for the planning
// panel. The signed-in owner only — the same rule as answering — because it
// lists every todo title on the host, which the overview does not.
func (s *server) handleBoardAgenda(w http.ResponseWriter, r *http.Request) {
	if who, why := s.needAnswerer(r); who == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": why})
		return
	}
	raw, err := s.boards.agendaRecord(time.Now().UTC())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(raw)
}

// handleBoardNeeds is the Needs you box's record for the top of every page: only
// the requests that wait on a choice, from the store itself. The board is
// megabytes and the agenda walks every checkout. Whoever may read the board may
// read this part of it.
func (s *server) handleBoardNeeds(w http.ResponseWriter, r *http.Request) {
	pending, err := ask.PendingNeeds()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "the open requests cannot be read: " + err.Error() + "; bashy approve list shows them"})
		return
	}
	now, out := time.Now(), map[string]any{}
	var newest *ask.Request
	open := 0
	asking := map[string]bool{}
	for _, r := range pending {
		if !ask.NeedsHuman(r, now) || r.ClearableReport() {
			continue
		}
		open++
		asking[r.Approval.Need.From] = true
		if newest == nil || r.Created.After(newest.Created) {
			newest = &r
		}
	}
	// Terminal waits wait on the person in the same box, so the light
	// read counts them and names the newest of either kind: that pair is
	// what the chat alert watches to announce a new arrival.
	waits := s.visibleWaits(r, now, asking)
	open += len(waits)
	out["count"], out["approvals"], out["severity"] = open, open, "none"
	if newest != nil {
		out["severity"] = "red"
		out["newest_approval"] = map[string]string{"id": newest.ID, "title": newest.Approval.Need.Title}
	}
	for _, wt := range waits {
		if newest == nil || wt.Created.After(newest.Created) {
			out["severity"] = "red"
			out["newest_approval"] = map[string]string{"id": wt.ID, "title": wt.Title}
		}
	}
	// A chat in front of the person, here or on their paired phone, names the
	// questions it has drawn.
	if shown := r.URL.Query().Get("shown"); shown != "" {
		if _, phone := s.phoneViewer(r, false); phone || s.localViewer(r, false) {
			s.notices.shown(strings.Split(shown, ","), now)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

type needSource struct {
	Mount     string `json:"mount"`
	CanAnswer bool   `json:"can_answer"`
	// Phone marks a paired phone: it reads, and has no sign-in that answers.
	Phone bool `json:"phone,omitempty"`
}

// needView is one "needs you" request as the sprint board shows it: what is
// asked, the options with the recommendation marked, how old it is and when
// it is due, and what `bashy approve show` names for it (the default, the
// precedent behind the recommendation, the declared fields and effects). A
// report — a request that needs no decision — is marked as one, and only when
// a clear-all may answer it. It never carries the requester's argv or cwd.
type needView struct {
	ID              string               `json:"id"`
	StewardQuestion bool                 `json:"steward_question,omitempty"`
	StewardRelay    bool                 `json:"steward_relay,omitempty"`
	Short           string               `json:"short"`
	Kind            string               `json:"kind"`
	Title           string               `json:"title"`
	State           string               `json:"state"`
	Urgency         string               `json:"urgency"`
	Options         []ask.ApprovalOption `json:"options,omitempty"`
	Recommend       string               `json:"recommend,omitempty"`
	Default         string               `json:"default,omitempty"`
	Precedent       string               `json:"precedent,omitempty"`
	Fields          []ask.FieldValue     `json:"fields,omitempty"`
	Effects         []string             `json:"effects,omitempty"`
	Refs            []string             `json:"refs,omitempty"`
	Risk            []string             `json:"risk,omitempty"`
	Sprint          string               `json:"sprint,omitempty"`
	From            string               `json:"from,omitempty"`
	FromLabel       string               `json:"from_label,omitempty"`
	Human           string               `json:"human"`
	Report          bool                 `json:"report,omitempty"`
	Created         time.Time            `json:"created"`
	Deadline        time.Time            `json:"deadline,omitzero"`
	AgeSeconds      int                  `json:"age_seconds"`
	// A terminal wait (today_waits.go) rides this same view: WaitKind names
	// its shape, SessionKey addresses its terminal. Empty for an ordinary request.
	WaitKind    string `json:"wait_kind,omitempty"`
	SessionKey  string `json:"session_key,omitempty"`
	WaitAgent   string `json:"wait_agent,omitempty"`
	RestartName string `json:"restart_name,omitempty"`
	ask.NeedContext
}

// needsForBoard lists the needs requests waiting on the human: open, overdue,
// or escalated from a delegate. A request the delegate is still handling is
// not an alert. Read on every overview request rather than cached with the
// board: it is a directory read, and an answered request must leave the
// alert at the next poll, not half a minute later.
func needsForBoard(now time.Time) []needView {
	pending, err := ask.PendingNeeds()
	if err != nil {
		return nil
	}
	labels := fleet.Labels()
	out := []needView{}
	for _, r := range pending {
		if !ask.NeedsHuman(r, now) {
			continue
		}
		n := r.Approval.Need
		short := r.ID
		if len(short) > 8 {
			short = short[:8]
		}
		// Format a copy so actions still address the registered agent.
		view, approval, need := r, *r.Approval, *n
		view.Approval, approval.Need = &approval, &need
		need.From = labels(n.From).Text()
		need.Delegate = labels(n.Delegate).Text()
		need.Occupants = make(map[string]string, len(n.Occupants))
		for seat, name := range n.Occupants {
			need.Occupants[seat] = labels(name).Text()
		}
		out = append(out, needView{
			ID: r.ID, Short: short, Kind: n.Kind, Title: n.Title, StewardQuestion: strings.HasPrefix(n.Key, "steward-start:"),
			State: ask.NeedState(r, now), Urgency: n.Urgency,
			Options: r.Approval.Options, Recommend: n.Recommend, Default: n.Default, Precedent: n.Precedent, Fields: n.Fields,
			Effects: r.Approval.Effects,
			Refs:    n.Refs, Risk: n.Risk,
			Sprint: r.Approval.Sprint, From: n.From, FromLabel: need.From, Human: n.Human,
			Report:  r.ClearableReport(),
			Created: r.Created, Deadline: n.Deadline,
			AgeSeconds:  int(now.Sub(r.Created).Seconds()),
			NeedContext: ask.DescribeNeed(view),
		})
	}
	return out
}

// boardAnswerer says who may answer on the board, and why not when nobody may.
//
// The board is reachable from anywhere through the cloud relay, and from the
// host on loopback. Loopback admits the machine owner WITHOUT a sign-in, which
// is fine for reading and not for answering: every agent on the host reaches
// loopback too. So an answer counts only from a signed-in session (minted for
// the host owner) or a cloud caller whose owner relationship outpost signed.
func (s *server) boardAnswerer(r *http.Request) (string, string) {
	user, via := s.userOf(r)
	switch via {
	case "session":
		// A paired device holds a session too (user#dev:ID), and its scope
		// may include the board; it reads the alert but never answers as
		// the owner. Only the owner's own sign-in does.
		if _, _, device := splitDeviceSubject(user); device {
			return "", "this is not available on a phone; use your computer"
		}
		owner := currentOSUser()
		if !hostauth.SameUser(user, owner) {
			return "", "only the host owner answers needs requests"
		}
		return owner, ""
	case "cloud":
		var secrets [][]byte
		if s.guard != nil && len(s.guard.Secret) > 0 {
			secrets = append(secrets, s.guard.Secret)
		}
		if t, ok := loadOutpostTrust(s.cloudApp()); ok && len(t.ssoSecret) > 0 {
			secrets = append(secrets, t.ssoSecret)
		}
		for _, secret := range secrets {
			if rel, ok := coopauth.VerifyRelationship(r, secret); ok && rel.Kind == coopauth.RelOwner {
				return currentOSUser(), ""
			}
		}
		return "", "only the host owner answers needs requests"
	}
	return "", "sign in to answer here, or answer at a shell with bashy approve"
}

// needAnswerer is boardAnswerer for the requests alone, with the owner's paired
// phone added (owner decision, 2026-12-27: a paired phone may answer). The
// phone counts only when the gate has just checked its pairing on this very
// request and it may open the board. A phone paired for someone else, a
// messenger pairing and an ended pairing stay out. Every other owner-only
// door keeps boardAnswerer.
func (s *server) needAnswerer(r *http.Request) (string, string) {
	if d, ok := pairedDevice(r); ok && d.Peer == nil && d.Principal == "" && s.deviceAllows(d, "/api/sprint") {
		return currentOSUser(), ""
	}
	return s.boardAnswerer(r)
}

// auditPhoneNeed records which phone answered; the decision itself names only
// the owner.
func auditPhoneNeed(r *http.Request, action, request, verdict string) {
	if d, ok := pairedDevice(r); ok {
		auditPairEvent(action, map[string]string{"device": d.ID, "device_name": d.Name, "request": request, "verdict": verdict})
	}
}

type needAnswerBody struct {
	Verdict string `json:"verdict"` // allow | deny
	Option  string `json:"option,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// stewardQuestion is the exact question emitted by steward start --ask.
type stewardQuestion struct {
	Type      string            `json:"type"`
	Member    string            `json:"member"`
	Binding   string            `json:"binding"`
	Action    string            `json:"action"`
	Authority steward.Authority `json:"authority"`
}

func (s *server) stewardAnswer(r *http.Request, req ask.Request, human string) (meet.StewardConditionalChange, error) {
	n := req.Approval.Need
	var q stewardQuestion
	if len(n.Refs) != 1 || n.Key != "steward-start:"+n.Refs[0] || json.Unmarshal([]byte(n.Refs[0]), &q) != nil || q.Type != "steward-start-v1" || q.Member == "" || q.Binding == "" {
		return meet.StewardConditionalChange{}, errors.New("invalid steward question; ask again")
	}
	action := "claim the vacant steward seat"
	if !q.Authority.Vacant {
		holder, err := json.Marshal(q.Authority.Holder)
		if err != nil {
			return meet.StewardConditionalChange{}, err
		}
		action = fmt.Sprintf("replace the current steward incumbent %s", holder)
	}
	title := fmt.Sprintf("Allow %s (%s) to %s at epoch %d? Answer this on this computer's page or a paired phone on the same network, not through dhnt.io.", q.Member, q.Binding, action, q.Authority.Epoch)
	if q.Action != action || n.Title != title || n.Kind != ask.NeedApproval || n.Human == "" {
		return meet.StewardConditionalChange{}, errors.New("steward question changed; ask again")
	}
	origin := ""
	if d, ok := pairedDevice(r); ok && d.Peer == nil && d.Principal == "" && s.deviceAllows(d, "/api/sprint") && d.ID != "" {
		origin = "paired-phone:" + d.ID
	} else if _, via := s.userOf(r); via == "session" && !coopauth.ArrivedViaCloud(r) {
		if c, err := r.Cookie(sessionCookie); err == nil && s.sessions != nil {
			if id, ok := s.sessions.AuditID(c.Value); ok {
				origin = "page-sign-in:" + id
			}
		}
	}
	if coopauth.ArrivedViaCloud(r) {
		return meet.StewardConditionalChange{}, errors.New("answer this steward question on this computer's page or a paired phone on the same network, not through dhnt.io")
	}
	if origin == "" {
		if _, via := s.userOf(r); via == "session" {
			return meet.StewardConditionalChange{}, errors.New("Sign in again on this page, then answer once more. Answer on this computer's page or a paired phone on the same network, not through dhnt.io")
		}
		return meet.StewardConditionalChange{}, errors.New("answer this steward question on this computer's page or a paired phone on the same network, not through dhnt.io")
	}
	if !req.Pending(time.Now()) {
		return meet.StewardConditionalChange{}, errors.New("steward question expired; ask again")
	}
	if meet.StewardHost == nil {
		return meet.StewardConditionalChange{}, errors.New("steward status unavailable; ask again")
	}
	st, err := meet.StewardHost.Status(r.Context())
	if err != nil {
		return meet.StewardConditionalChange{}, fmt.Errorf("steward status unavailable: %w", err)
	}
	if st.Authority != nil && st.Authority.Epoch != q.Authority.Epoch {
		return meet.StewardConditionalChange{}, errors.New("steward epoch changed; ask again")
	}
	if st.Authority == nil || !reflect.DeepEqual(*st.Authority, q.Authority) || st.Bindings == nil || st.Bindings[q.Member] != q.Binding {
		return meet.StewardConditionalChange{}, errors.New("steward seat or member changed; ask again")
	}
	return meet.StewardConditionalChange{Agent: q.Member, Binding: q.Binding, Action: q.Action, Authority: q.Authority, Origin: origin, RequestID: req.ID, Owner: human, ExpiresAt: req.Expires}, nil
}

// handleNeedAnswer is one of the board's two writes: the human answers one
// needs request. It takes no identity from the request body; the answerer is
// the authenticated caller (boardAnswerer), and pkg/ask refuses anyone who is not
// the request's human. It touches no lease, no sprint and no run.
func (s *server) handleNeedAnswer(w http.ResponseWriter, r *http.Request) {
	human, why := s.needAnswerer(r)
	if human == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": why})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if strings.HasPrefix(id, "wait-") {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "Open terminal to answer this prompt."})
		return
	}
	var in needAnswerBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "malformed request"})
		return
	}
	if in.Verdict != ask.VerdictAllow && in.Verdict != ask.VerdictDeny {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "verdict must be allow or deny"})
		return
	}
	req, err := ask.Find(id)
	if err != nil || !req.IsNeed() {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no needs request " + id})
		return
	}
	d := ask.Decision{Verdict: in.Verdict, OptionID: strings.TrimSpace(in.Option), Reason: strings.TrimSpace(in.Reason)}
	isSteward := strings.HasPrefix(req.Approval.Need.Key, "steward-start:")
	var change meet.StewardConditionalChange
	opts := ask.DecideOpts{Via: ask.ViaBoard, Caller: ask.Caller{Human: human}}
	if isSteward && in.Verdict == ask.VerdictAllow {
		if d.OptionID != "" && d.OptionID != ask.VerdictAllow {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "select yes to grant the steward seat"})
			return
		}
		var err error
		change, err = s.stewardAnswer(r, req, human)
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
			return
		}
		opts.NeedDigest = ask.NeedDigest(req)
		opts.ExpiresAt = req.Expires
	}
	settled, err := ask.Decide(req.ID, d, opts)
	if err != nil {
		switch {
		case errors.Is(err, ask.ErrDecided):
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
		case errors.Is(err, ask.ErrNotYours):
			writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		}
		return
	}
	auditPhoneNeed(r, "need.phone_answered", req.ID, in.Verdict)
	s.needsChanged()
	dec, found := ask.LoadDecision(req.ID)
	if isSteward && in.Verdict == ask.VerdictAllow {
		if !reflect.DeepEqual(settled, req) || !found || dec.Verdict != ask.VerdictAllow || dec.Via != ask.ViaBoard || dec.By != human || dec.OnBehalfOf != "" || dec.OptionID != d.OptionID || dec.Reason != d.Reason || dec.Always || dec.Instruction != "" || dec.ProposedBy != "" {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "owner decision could not be verified; ask again"})
			return
		}
		if _, err := meet.ChangeStewardConditional(s.opts.Ctx, human, change); err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error() + "; ask again"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": req.ID, "decision": dec})
}

// handleNeedClearReports is the board's other write: the human clears the
// reports in one go. The set is the server's and never the request's — the
// body is not read — so it answers reports and nothing else: not an approval,
// a decision or a tagged request (ask.ClearReports).
func (s *server) handleNeedClearReports(w http.ResponseWriter, r *http.Request) {
	human, why := s.needAnswerer(r)
	if human == "" {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": why})
		return
	}
	cleared, err := ask.ClearReports(time.Now().UTC(), ask.Caller{Human: human})
	if err != nil && cleared == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	auditPhoneNeed(r, "need.phone_cleared_reports", strconv.Itoa(cleared), ask.VerdictAllow)
	s.needsChanged()
	body := map[string]any{"cleared": cleared}
	if err != nil {
		body["error"] = err.Error()
	}
	writeJSON(w, http.StatusOK, body)
}

// needsChanged is called after a write to the needs list: the live list has
// already changed, so its gauge is refreshed on the next read too, without
// waiting for the normal board TTL.
func (s *server) needsChanged() {
	s.boards.forgetAgenda()
	if s.stewardWindow {
		s.boards.mu.Lock()
		s.boards.board = nil
		s.boards.mu.Unlock()
	}
}
