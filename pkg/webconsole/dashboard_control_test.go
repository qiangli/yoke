package webconsole

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %d want %d: %s", path, w.Code, want, w.Body.String())
		}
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
