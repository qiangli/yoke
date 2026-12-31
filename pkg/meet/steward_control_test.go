package meet

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/coopauth"
)

type fakeStewardHost struct {
	status                     StewardStatus
	starts, stops              int
	startAgent, confirm, reply string
	auto                       bool
}

func (f *fakeStewardHost) Status(context.Context) (StewardStatus, error) { return f.status, nil }
func (f *fakeStewardHost) Start(_ context.Context, req StewardStartRequest, reply string) (string, error) {
	f.starts++
	f.startAgent, f.confirm, f.reply, f.auto = req.Agent, req.Confirm, reply, req.Auto
	return "starting " + req.Agent, nil
}
func (f *fakeStewardHost) Stop(_ context.Context, reply string) (string, error) {
	f.stops++
	f.reply = reply
	return "stopping", nil
}

func installFakeStewardHost(t *testing.T, h StewardHostControl) {
	t.Helper()
	old := StewardHost
	StewardHost = h
	t.Cleanup(func() { StewardHost = old })
}

func TestStewardControlOwnerStatusStartStop(t *testing.T) {
	dmEnv(t)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	host := &fakeStewardHost{status: StewardStatus{Seat: "vacant", Agents: []StewardAgentOption{{Name: "codex-a", Tool: "codex"}}}}
	installFakeStewardHost(t, host)
	h := newServeHandler(context.Background(), MountOptions{})

	w := meetAPIRequest(t, h, http.MethodGet, "/api/steward", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status code=%d body=%s", w.Code, w.Body.String())
	}
	var st StewardStatus
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || st.Seat != "vacant" || len(st.Agents) != 1 {
		t.Fatalf("status = %+v, %v", st, err)
	}

	w = meetAPIRequest(t, h, http.MethodPost, "/api/steward/start", `{"agent":"codex","confirm":"4"}`)
	if w.Code != http.StatusAccepted || host.starts != 1 || host.startAgent != "codex" || host.confirm != "4" {
		t.Fatalf("start code=%d starts=%d agent=%q body=%s", w.Code, host.starts, host.startAgent, w.Body.String())
	}
	if dm, err := roomOf("dm-tester-steward"); err != nil || host.reply != dm.ID {
		t.Fatalf("start reply room = %q, want the owner's private steward chat (%v)", host.reply, err)
	}

	w = meetAPIRequest(t, h, http.MethodPost, "/api/steward/start", `{"auto":true}`)
	if w.Code != http.StatusAccepted || host.starts != 2 || !host.auto {
		t.Fatalf("auto start code=%d starts=%d auto=%v", w.Code, host.starts, host.auto)
	}

	w = meetAPIRequest(t, h, http.MethodPost, "/api/steward/stop", ``)
	if w.Code != http.StatusAccepted || host.stops != 1 {
		t.Fatalf("stop code=%d stops=%d body=%s", w.Code, host.stops, w.Body.String())
	}
}

// A request through the cloud relay is a member's browser, never the host
// owner at this machine: refused, and the host is never called.
func TestStewardControlRefusesCloudCallers(t *testing.T) {
	dmEnv(t)
	host := &fakeStewardHost{}
	installFakeStewardHost(t, host)
	h := newServeHandler(context.Background(), MountOptions{})
	for _, path := range []string{"/api/steward/start", "/api/steward/stop"} {
		r := httptest.NewRequest(http.MethodPost, "http://localhost"+path, strings.NewReader(`{"agent":"codex"}`))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(coopauth.HdrForwardedPrefix, "/matrix/h/box/app/meet")
		r.Header.Set(coopauth.HdrRemoteUser, "tester")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code < 400 {
			t.Fatalf("%s via cloud: code=%d, want refused", path, w.Code)
		}
	}
	if host.starts != 0 || host.stops != 0 {
		t.Fatalf("cloud caller reached the host: starts=%d stops=%d", host.starts, host.stops)
	}
}

func TestStewardControlNilHost(t *testing.T) {
	dmEnv(t)
	installFakeStewardHost(t, nil)
	h := newServeHandler(context.Background(), MountOptions{})
	w := meetAPIRequest(t, h, http.MethodGet, "/api/steward", "")
	if w.Code != http.StatusNotImplemented || !strings.Contains(w.Body.String(), "not supported") {
		t.Fatalf("nil host: code=%d body=%s", w.Code, w.Body.String())
	}
}

// REGRESSION (sprint 780): a private steward chat is owned by whoever opened
// it, so a member's own chat must not switch this host's steward.
func TestStewardSwitchRefusedForNonHostHumanInOwnDM(t *testing.T) {
	dmEnv(t)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	hook := &fakeSwitchHook{}
	installFakeSwitch(t, hook)

	dm, err := ensureRelayDM("steward", "member")
	if err != nil {
		t.Fatal(err)
	}
	reply, err := PostAs(dm.room.ID, "member", "steward", "switch to evil-agent")
	if err != nil {
		t.Fatal(err)
	}
	if hook.calls != 0 || !strings.Contains(reply.Text, "refused") {
		t.Fatalf("member switched the host steward from their own chat: calls=%d reply=%q", hook.calls, reply.Text)
	}
}

// The host can be a separate process. Check both JSON boundaries, from
// window status to the meet server and back out to the owner.
func TestStewardStatusKeptSeatAndStartOutcome(t *testing.T) {
	dmEnv(t)
	host := &fakeStewardHost{}
	const status = `{"seat":"lapsed","seat_kept":true,"epoch":5,"start_outcome":{"ok":false,"detail":"launch failed","fix":"bashy steward start --agent demo"}}`
	if err := json.Unmarshal([]byte(status), &host.status); err != nil {
		t.Fatal(err)
	}
	installFakeStewardHost(t, host)
	h := newServeHandler(context.Background(), MountOptions{})
	w := meetAPIRequest(t, h, http.MethodGet, "/api/steward", "")
	var st struct {
		Kept    bool `json:"seat_kept"`
		Outcome struct {
			OK          *bool
			Detail, Fix string
		} `json:"start_outcome"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || w.Code != http.StatusOK ||
		!st.Kept || st.Outcome.OK == nil || *st.Outcome.OK || st.Outcome.Detail != "launch failed" ||
		st.Outcome.Fix != "bashy steward start --agent demo" {
		t.Fatalf("status code=%d body=%s err=%v", w.Code, w.Body.String(), err)
	}
}

// Host-only comparison data must survive the subprocess JSON boundary but not
// be sent to the browser, even to the local owner.
func TestStewardStatusHostComparisonJSON(t *testing.T) {
	dmEnv(t)
	const wire = `{"seat":"vacant","epoch":0,"authority":{"holder":{"kind":"agent","name":"prior","episode":"run-1"},"epoch":0,"vacant":true},"bindings":{"member":"tool:model"}}`
	var host fakeStewardHost
	if err := json.Unmarshal([]byte(wire), &host.status); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(host.status)
	if err != nil {
		t.Fatal(err)
	}
	var round StewardStatus
	if err := json.Unmarshal(data, &round); err != nil || round.Authority == nil || !round.Authority.Vacant || round.Authority.Holder.Episode != "run-1" || round.Bindings["member"] != "tool:model" {
		t.Fatalf("round trip: %+v, %v", round, err)
	}
	installFakeStewardHost(t, &host)
	w := meetAPIRequest(t, newServeHandler(context.Background(), MountOptions{}), http.MethodGet, "/api/steward", "")
	var body map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK {
		t.Fatalf("response: %s, %v", w.Body.String(), err)
	}
	if _, ok := body["authority"]; ok {
		t.Fatal("authority exposed")
	}
	if _, ok := body["bindings"]; ok {
		t.Fatal("bindings exposed")
	}
}
