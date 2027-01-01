// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/qiangli/yoke/pkg/team"
)

// StewardAgentOption is one agent the steward can run on, as the Steward
// window lists it.
type StewardAgentOption struct {
	Name    string      `json:"name"`
	Tool    string      `json:"tool,omitempty"`
	Model   string      `json:"model,omitempty"`
	Band    int         `json:"band,omitempty"`
	Current bool        `json:"current,omitempty"`
	Badge   *team.Badge `json:"badge,omitempty"`
}

// StewardStartOutcome is the result of the host's last start attempt.
type StewardStartOutcome struct {
	SchemaVersion string    `json:"schema_version"`
	Agent         string    `json:"agent"`
	StartedAt     time.Time `json:"started_at"`
	OK            bool      `json:"ok"`
	Detail        string    `json:"detail,omitempty"`
	Fix           string    `json:"fix,omitempty"`
}

// StewardStatus is the steward's state as the Steward window shows it.
type StewardStatus struct {
	// Seat is the seat's state: live, vacant, lapsed, or what the host reports.
	Seat string `json:"seat"`
	// Running is true while a supervisor is running an agent on the seat.
	Running   bool        `json:"running"`
	Agent     string      `json:"agent,omitempty"`
	Badge     *team.Badge `json:"badge,omitempty"`
	Epoch     uint64      `json:"epoch,omitempty"`
	Heartbeat string      `json:"heartbeat,omitempty"`
	// StoppedByUser is true after the person stopped the steward on purpose.
	// The app does not auto-start it then; only the person's Start does.
	StoppedByUser bool                 `json:"stopped_by_user,omitempty"`
	SeatKept      bool                 `json:"seat_kept"`
	StartOutcome  *StewardStartOutcome `json:"start_outcome,omitempty"`
	// Busy names an action still in progress (a stop waiting for the note).
	Busy   string               `json:"busy,omitempty"`
	Detail string               `json:"detail,omitempty"`
	Agents []StewardAgentOption `json:"agents"`
	// Members says for each agent of the fleet whether it can take the seat:
	// StewardMemberOK or why not. Agents lists one agent for each tool and
	// model, so it cannot answer that for a named member. An agent too weak
	// for the seat is absent. Nil means the host does not say.
	Members map[string]string `json:"members,omitempty"`
	// Authority and Bindings are host-only comparison data, stripped from browser responses.
	Authority *steward.Authority `json:"authority,omitempty"`
	Bindings  map[string]string  `json:"bindings,omitempty"`
}

// The answers in StewardStatus.Members.
const (
	StewardMemberOK       = "ok"
	StewardMemberNotReady = "not_ready" // its tool is not installed
	StewardMemberNoQuota  = "no_quota"  // its plan or budget is used up
)

// CanSteward reports whether agent can take the seat on this host.
func (st StewardStatus) CanSteward(agent string) bool {
	return st.Members[agent] == StewardMemberOK ||
		slices.ContainsFunc(st.Agents, func(a StewardAgentOption) bool { return a.Name == agent })
}

// StewardStartRequest is a Start from the Steward app. Confirm is the seat's
// epoch as the person typed it. Auto is the app's own start when it opens and
// the steward is off: no typed epoch, and the host refuses it after the person
// stopped the steward on purpose.
type StewardStartRequest struct {
	Agent   string `json:"agent"`
	Confirm string `json:"confirm"`
	Auto    bool   `json:"auto"`
}

// StewardHostControl is what the embedding host supplies so the Steward app
// can read and drive the host's steward. meet owns the routes and the owner
// gate; the host owns the steward. Start and Stop return at once with a line to
// show; anything slow runs in the background and posts its outcome to
// replyRoom, the owner's private steward chat. confirm is the seat's epoch as
// the person typed it in the app: the host's seat verifier decides what it is
// worth.
type StewardHostControl interface {
	Status(ctx context.Context) (StewardStatus, error)
	Start(ctx context.Context, req StewardStartRequest, replyRoom string) (string, error)
	Stop(ctx context.Context, replyRoom string) (string, error)
}

// StewardConditionalChange describes the exact question the owner answered.
// Origin and RequestID are audit identifiers, not credentials.
type StewardConditionalChange struct {
	Agent     string
	Binding   string
	Action    string
	Authority steward.Authority
	Origin    string
	RequestID string
	Owner     string
	ExpiresAt time.Time
}

// StewardConditionalHost must enforce every condition at the final operation.
// A preliminary status check alone is insufficient.
type StewardConditionalHost interface {
	ChangeConditional(context.Context, StewardConditionalChange, string) (string, error)
}

// ChangeStewardConditional is for an answer authenticated in this process.
// Hosts without an atomic conditional operation must refuse the change.
func ChangeStewardConditional(ctx context.Context, human string, req StewardConditionalChange) (string, error) {
	if !isHostHuman(human) {
		return "", errors.New("only this computer's owner can change the steward")
	}
	if strings.TrimSpace(req.Agent) == "" || strings.TrimSpace(req.Binding) == "" ||
		req.Owner != human || req.ExpiresAt.IsZero() || !time.Now().Before(req.ExpiresAt) || strings.TrimSpace(req.Action) == "" || strings.TrimSpace(req.Origin) == "" || strings.TrimSpace(req.RequestID) == "" {
		return "", errors.New("incomplete conditional steward request")
	}
	host, ok := StewardHost.(StewardConditionalHost)
	if !ok {
		return "", errors.New("this host cannot enforce a conditional steward change; ask again when supported")
	}
	return host.ChangeConditional(ctx, req, stewardReplyRoom(human))
}

// StewardHost is nil until a host that runs stewards installs one. With no
// host, the routes say so instead of pretending.
var StewardHost StewardHostControl

// isHostHuman reports whether who is this host's own human: the OS user meet
// runs as. Steward control is a HOST power, so a room owner is not enough: the
// owner of a private chat is whoever opened it, which for a member signed in
// through the relay is somebody else's person.
func isHostHuman(who string) bool {
	host := humanName()
	if sameHuman(who, host) {
		return true
	}
	return sameHuman(who, canonAgent(host))
}

// requireHostHuman writes a 403 and returns false unless the caller is this
// host's human.
func requireHostHuman(w http.ResponseWriter, r *http.Request) (string, bool) {
	who := actorOf(r)
	// LOCAL ONLY: a request through the cloud relay is a member's browser,
	// never this host's owner at this machine.
	if coopauth.ArrivedViaCloud(r) || !isHostHuman(who) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": fmt.Sprintf("steward control is for this host's owner only; %q is not the owner", who),
		})
		return who, false
	}
	return who, true
}

func requireStewardHost(w http.ResponseWriter) bool {
	if StewardHost == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]any{
			"error": "steward control is not supported by this host",
		})
		return false
	}
	return true
}

func handleStewardStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireHostHuman(w, r); !ok || !requireStewardHost(w) {
		return
	}
	st, err := StewardHost.Status(r.Context())
	if err != nil {
		apiErr(w, err)
		return
	}
	if st.Agents == nil {
		st.Agents = []StewardAgentOption{}
	}
	populateStewardBadges(&st)
	st.Authority = nil
	st.Bindings = nil
	writeJSON(w, http.StatusOK, st)
}

func populateStewardBadges(st *StewardStatus) {
	cat := fleet.New()
	labels := fleet.Labels()
	roles := meetAgentRoles(time.Now())
	labelFor := func(name, tool, model string, band int) fleet.AgentLabel {
		if a, ok := cat.Agent(name); ok {
			l := labels(a.Name)
			if model != "" && a.Model != "" && model != a.Model {
				// A-185: its level is the member's only while it runs the member's own model.
				other := fleet.AgentLabel{Nick: l.Nick, Tool: l.Tool, Level: band}
				if m, ok := cat.Model(model); ok {
					other.Model = m.Display
					if band == 0 || band == m.Band {
						other.Level, other.Source = m.Band, m.BandSource
					}
				}
				return other
			}
			return l
		}
		l := fleet.AgentLabel{Nick: name, Level: band}
		if t, ok := cat.Tool(tool); ok && t.Display != "" {
			l.Tool = t.Display
		}
		if m, ok := cat.Model(model); ok {
			l.Model = m.Display
			if band == 0 || band == m.Band {
				l.Level, l.Source = m.Band, m.BandSource
			}
		}
		return l
	}
	for i := range st.Agents {
		a := &st.Agents[i]
		if a.Badge != nil || a.Name == "" {
			continue
		}
		kinds := roles(a.Name)
		if (st.Running || a.Current) && a.Name == st.Agent && !slices.Contains(kinds, "steward") {
			kinds = append(kinds, "steward")
		}
		a.Badge = team.NewBadge(labelFor(a.Name, a.Tool, a.Model, a.Band), kinds...)
	}
	if st.Badge == nil && st.Running && st.Agent != "" {
		var tool, model string
		var band int
		for _, a := range st.Agents {
			if a.Name == st.Agent {
				tool, model, band = a.Tool, a.Model, a.Band
				break
			}
		}
		kinds := roles(st.Agent)
		if !slices.Contains(kinds, "steward") {
			kinds = append(kinds, "steward")
		}
		st.Badge = team.NewBadge(labelFor(st.Agent, tool, model, band), kinds...)
	}
}

// stewardReplyRoom is the owner's private steward chat, created if needed, so
// a slow action's outcome lands where the owner is looking.
func stewardReplyRoom(who string) string {
	dm, err := ensureRelayDM(stewardSwitchRole, who)
	if err != nil || dm.room == nil {
		return ""
	}
	return dm.room.ID
}

func handleStewardStart(ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, ok := requireHostHuman(w, r)
		if !ok || !requireStewardHost(w) {
			return
		}
		var body StewardStartRequest
		if err := decodeBody(r, &body); err != nil {
			apiErr(w, err)
			return
		}
		// The server's context, not the request's: a start outlives the 202.
		body.Agent, body.Confirm = strings.TrimSpace(body.Agent), strings.TrimSpace(body.Confirm)
		msg, err := StewardHost.Start(ctx, body, stewardReplyRoom(who))
		if err != nil {
			apiErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "accepted", "message": msg})
	}
}

func handleStewardStop(ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, ok := requireHostHuman(w, r)
		if !ok || !requireStewardHost(w) {
			return
		}
		msg, err := StewardHost.Stop(ctx, stewardReplyRoom(who))
		if err != nil {
			apiErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "accepted", "message": msg})
	}
}

// ErrStewardConfirm says the typed number is not the one the page showed.
var ErrStewardConfirm = errors.New("type the number shown to confirm")

// ReusesSeat applies only to the selected holder of a kept seat.
func (st StewardStatus) ReusesSeat(name string) bool {
	return st.SeatKept && st.Authority != nil && name != "" && strings.EqualFold(st.Authority.Holder.Name, name)
}

// StewardConfirm is the number the person types before a steward starts, and
// whether one is needed. A running steward hands over by itself, and a seat
// that was kept needs no second confirmation.
func StewardConfirm(st StewardStatus) (string, bool) {
	return strconv.FormatUint(st.Epoch, 10), !st.Running && !st.SeatKept
}

// ChangeSteward gives the steward's role to agent for this host's human, by
// the controls the Steward window already has: a running steward hands over
// with its note, and with none running the agent starts. ctx must outlive the
// request. The outcome is posted to the owner's private steward chat.
func ChangeSteward(ctx context.Context, human, agent, confirm string) (string, error) {
	if !isHostHuman(human) {
		return "", errors.New("only this computer's owner can change the steward")
	}
	if StewardHost == nil {
		return "", errors.New("this host cannot run a steward; use bashy steward start")
	}
	st, err := StewardHost.Status(ctx)
	if err != nil {
		return "", err
	}
	if !st.CanSteward(agent) {
		return "", fmt.Errorf("%s cannot be the steward here; see bashy steward start --help", agent)
	}
	if st.Running {
		if strings.EqualFold(st.Agent, agent) {
			return "", errors.New("this member is the steward now")
		}
		if SwitchPermanentRole == nil {
			return "", errors.New("this host cannot change a running steward; use bashy steward switch")
		}
		if err := SwitchPermanentRole(WithSwitchReplyRoom(ctx, stewardReplyRoom(human)), stewardSwitchRole, agent); err != nil {
			return "", err
		}
		return "handover", nil
	}
	if want, _ := StewardConfirm(st); !st.ReusesSeat(agent) && strings.TrimSpace(confirm) != want {
		return "", ErrStewardConfirm
	}
	if _, err := StewardHost.Start(ctx, StewardStartRequest{Agent: agent, Confirm: strings.TrimSpace(confirm)}, stewardReplyRoom(human)); err != nil {
		return "", err
	}
	return "start", nil
}
