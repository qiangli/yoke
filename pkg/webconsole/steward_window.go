package webconsole

import (
	"context"
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/meet"
)

func init() {
	meet.StewardDashboard = func(ctx context.Context) http.Handler {
		return stewardDashboardServer(ctx).stewardHandler()
	}
	// The door on the standalone server verifies a relayed request with the key
	// outpost keeps for its meet app. This is the file the console already
	// reads to verify outpost's stamps on its own routes.
	meet.OutpostAppKeys = outpostAppKeys
}

func outpostAppKeys(app string) [][]byte {
	t, ok := loadOutpostTrust(app)
	if !ok {
		return nil
	}
	return [][]byte{t.ssoSecret, t.appSecret} // an empty key opens nothing
}

func stewardDashboardServer(ctx context.Context) *server {
	s := &server{opts: Options{Ctx: ctx}, stewardWindow: true}
	s.initLoginSessions()
	return s
}

// Only the standalone tray window uses this mux. The apps listener retains
// its own sign-in requirement and the complete sprint board.
func (s *server) stewardHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /api/login", s.handleLogin)
	mux.HandleFunc("GET /api/sprint", s.handleBoardOverview)
	mux.HandleFunc("POST /api/sprint/needs/{id}", s.handleNeedAnswer)
	mux.HandleFunc("POST /api/sprint/needs/reports/clear", s.handleNeedClearReports)
	mux.HandleFunc("GET /api/sprint/stream", s.handleBoardStream)
	mux.HandleFunc("GET /api/sprint/panel/{id}", s.handleBoardPanel)
	mux.HandleFunc("GET /api/steward/trip", s.handleDashboardTrip)
	mux.HandleFunc("GET /api/inbox", s.handleInboxRoster)
	s.dashboardControls(mux, nil)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if strings.HasPrefix(name, "api/") || !serveEmbeddedAsset(w, r, name) {
			http.NotFound(w, r)
		}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.dashboardOwner(w, r) {
			mux.ServeHTTP(w, r)
		}
	})
}
