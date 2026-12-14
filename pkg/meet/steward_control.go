// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
)

// StewardAgentOption is one agent the steward can run on, as the Steward
// window lists it.
type StewardAgentOption struct {
	Name    string `json:"name"`
	Tool    string `json:"tool,omitempty"`
	Model   string `json:"model,omitempty"`
	Band    int    `json:"band,omitempty"`
	Current bool   `json:"current,omitempty"`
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
	Running   bool   `json:"running"`
	Agent     string `json:"agent,omitempty"`
	Epoch     uint64 `json:"epoch,omitempty"`
	Heartbeat string `json:"heartbeat,omitempty"`
	// StoppedByUser is true after the person stopped the steward on purpose.
	// The app does not auto-start it then; only the person's Start does.
	StoppedByUser bool                 `json:"stopped_by_user,omitempty"`
	SeatKept      bool                 `json:"seat_kept"`
	StartOutcome  *StewardStartOutcome `json:"start_outcome,omitempty"`
	// Busy names an action still in progress (a stop waiting for the note).
	Busy   string               `json:"busy,omitempty"`
	Detail string               `json:"detail,omitempty"`
	Agents []StewardAgentOption `json:"agents"`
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
	writeJSON(w, http.StatusOK, st)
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
