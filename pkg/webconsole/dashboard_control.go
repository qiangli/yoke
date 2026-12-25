package webconsole

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/resources"
	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/weave"
)

// ownHostName accepts loopback names, plain addresses, which no DNS answer can
// redirect, and this computer's own name.
func ownHostName(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if isLoopbackHost(host) || net.ParseIP(host) != nil {
		return true
	}
	self, err := os.Hostname()
	if err != nil || self == "" {
		return false
	}
	short, _, _ := strings.Cut(self, ".")
	return strings.EqualFold(host, self) || strings.EqualFold(host, short) || strings.EqualFold(host, short+".local")
}

func (s *server) dashboardOwner(w http.ResponseWriter, r *http.Request) bool {
	// Board approvals also accept a signed relay owner. Machine controls
	// require the local owner, even when a relay connects over loopback.
	if coopauth.ArrivedViaCloud(r) || (s.stewardWindow && !coopauth.IsLoopbackAddr(r.RemoteAddr)) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Open the Steward window on this host or sign in locally as the host owner."})
		return false
	}
	// A web page can point its own name at this address. Such a request looks
	// same-origin, so the name itself has to be one of ours.
	if !ownHostName(r.Host) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "This name is not this computer's. Open the console at http://localhost with the port that bashy shows, or by its IP address."})
		return false
	}
	owner, why := s.boardAnswerer(r)
	if owner == "" && !s.stewardWindow {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": why})
		return false
	}
	// WebSocket handshakes are GETs. Check their port as well, even on loopback.
	origin := r.Header.Get("Origin")
	if !isSameOrigin(r) || origin != "" && !strings.EqualFold(origin, coopauth.ExternalBase(r)) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Cross-origin control refused. Open the Steward window on this host."})
		return false
	}
	return true
}

func (s *server) dashboardControls(mux *http.ServeMux, host http.Handler) {
	mux.HandleFunc("GET /api/sessions/{id}/console", s.handleSessionConsole)
	mux.HandleFunc("POST /api/sessions/{id}/steer", s.handleSessionSteer)
	mux.HandleFunc("POST /api/sessions/{id}/interrupt", s.handleSessionInterrupt)
	for _, action := range []string{"pause", "resume", "kill"} {
		mux.HandleFunc("POST /api/sessions/{id}/"+action, func(w http.ResponseWriter, r *http.Request) {
			if !s.dashboardOwner(w, r) {
				return
			}
			id := r.PathValue("id")
			if err := weave.ControlSession(r.Context(), id, action, func(ctx context.Context, pid int) (string, error) {
				p, err := resources.LookupProcessIdentity(ctx, pid)
				return p.StartID, err
			}); err != nil {
				writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"action": action, "id": id})
		})
	}
	for _, action := range []string{"start", "stop"} {
		mux.HandleFunc("POST /api/steward/"+action, func(w http.ResponseWriter, r *http.Request) {
			if !s.dashboardOwner(w, r) {
				return
			}
			if host == nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Meet unavailable. Start it with bashy meet serve."})
				return
			}
			host.ServeHTTP(w, r)
		})
	}
	mux.HandleFunc("POST /api/shape/auto", s.handleShapeAuto)
	mux.HandleFunc("GET /api/voice/transcribe", s.handleVoiceTranscribe)
	mux.HandleFunc("POST /api/voice/transcribe", s.handleVoiceTranscribe)
}

func (s *server) handleShapeAuto(w http.ResponseWriter, r *http.Request) {
	if !s.dashboardOwner(w, r) {
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil || in.Enabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Send enabled as true or false, or use bashy shape auto on or off."})
		return
	}
	home, err := s.opts.Shape.home()
	if err == nil {
		err = state.SetAuto(home, *in.Enabled)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error() + ". Check bashy shape auto."})
		return
	}
	writeJSON(w, http.StatusOK, in)
}
