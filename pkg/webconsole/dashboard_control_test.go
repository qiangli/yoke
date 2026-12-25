package webconsole

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/websession"
)

type dashboardSteward struct {
	meet.StewardHostControl
	starts, stops int
}

func (h *dashboardSteward) Start(_ context.Context, req meet.StewardStartRequest, _ string) (string, error) {
	h.starts++
	return "starting " + req.Agent, nil
}
func (h *dashboardSteward) Stop(context.Context, string) (string, error) {
	h.stops++
	return "stopping", nil
}

func TestDashboardControlsOwner(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	host := &dashboardSteward{}
	orig := meet.StewardHost
	meet.StewardHost = host
	t.Cleanup(func() { meet.StewardHost = orig })
	store := websession.NewStore(time.Hour, []byte("test-key-test-key-test-key-32byt"))
	_, h, close, err := newHandler(Options{Ctx: t.Context(), Sessions: store, RequireLogin: true, Shape: ShapeOptions{Home: home}})
	if err != nil {
		t.Fatal(err)
	}
	defer close()
	post := func(user, path, body string, want int) {
		t.Helper()
		token, err := store.Mint(user)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/api/"+path, strings.NewReader(body))
		r.Host = "localhost"
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %d want %d: %s", path, w.Code, want, w.Body.String())
		}
	}
	// Unattended shaping defaults off (5662b92a): guest cannot turn it on.
	if state.AutoEnabled(home) {
		t.Fatal("expected auto shaping off by default")
	}
	post("guest", "shape/auto", `{"enabled":true}`, 403)
	if state.AutoEnabled(home) {
		t.Fatal("guest turned auto shaping on")
	}
	if err := state.SetAuto(home, true); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"steward/start", "steward/stop", "shape/auto", "sessions/x/pause", "sessions/x/resume", "sessions/x/kill"} {
		post("guest", path, `{"enabled":false}`, 403)
	}
	if !state.AutoEnabled(home) || host.starts+host.stops != 0 {
		t.Fatal("guest changed host")
	}
	post(currentOSUser(), "shape/auto", "{}", 400)
	post(currentOSUser(), "shape/auto", `{"enabled":false}`, 200)
	if state.AutoEnabled(home) {
		t.Fatal("shape still on")
	}
	post(currentOSUser(), "shape/auto", `{"enabled":true}`, 200)
	if !state.AutoEnabled(home) {
		t.Fatal("shape still off")
	}
	post(currentOSUser(), "steward/start", `{"agent":"demo"}`, 202)
	post(currentOSUser(), "steward/stop", "{}", 202)
	if host.starts != 1 || host.stops != 1 {
		t.Fatal("did not reuse meet host")
	}
}

// A signed owner relationship suffices for board approvals. It must not
// grant console access or control of local processes through the relay.
func TestDashboardRefusesRelayOwner(t *testing.T) {
	secret := []byte("test-only-relationship-key")
	s := &server{guard: &coopauth.Guard{Secret: secret}}
	mux := http.NewServeMux()
	s.dashboardControls(mux, nil)
	for _, path := range []string{"sessions/x/console", "sessions/x/steer", "sessions/x/interrupt", "sessions/x/pause", "sessions/x/resume", "sessions/x/kill", "steward/start", "steward/stop", "shape/auto", "voice/transcribe"} {
		method := http.MethodPost
		if strings.HasSuffix(path, "/console") {
			method = http.MethodGet
		}
		r := httptest.NewRequest(method, "/api/"+path, strings.NewReader("{}"))
		r.RemoteAddr = "127.0.0.1:4321"
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		r.Header.Set(coopauth.HdrForwardedPrefix, "/cloud/apps")
		r.Header.Set(coopauth.HdrRelationship, coopauth.RelOwner)
		r.Header.Set(coopauth.HdrIdentityTs, ts)
		r.Header.Set(coopauth.HdrRemoteUser, "owner")
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte("v2\nowner\n\n\n\nowner\n/cloud/apps\n" + ts))
		r.Header.Set(coopauth.HdrRelationshipSig, hex.EncodeToString(mac.Sum(nil)))
		if name, why := s.boardAnswerer(r); name == "" {
			t.Fatalf("fixture is not a board owner: %s", why)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d, want 403", path, w.Code)
		}
	}
}
