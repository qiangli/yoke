// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
)

func setupTeamTestEnv(t *testing.T) (http.Handler, *server, *http.Cookie, *agentpool.Pool) {
	t.Helper()
	tmp := t.TempDir()
	bashyHome := filepath.Join(tmp, ".bashy")
	poolDir := filepath.Join(bashyHome, "fleet", "pool")
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(poolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeClaude := filepath.Join(binDir, "claude")
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", bashyHome)
	t.Setenv("USER", currentOSUser())
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cat := fleet.New()
	if tool, ok := cat.Tool("claude"); ok {
		tool.CLI.Binary = fakeClaude
		_ = cat.SaveTool(tool)
	} else {
		_ = cat.SaveTool(fleet.Tool{Name: "claude", CLI: fleet.ToolCLI{Binary: fakeClaude}})
	}
	for _, m := range []fleet.Model{
		{Name: "secret-model-1", Kind: fleet.ModelKindLocal},
		{Name: "secret-model-2", Kind: fleet.ModelKindLocal},
	} {
		if err := cat.SaveModel(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []fleet.Agent{
		{Name: "yara-tm", Nick: "Yara", Tool: "claude", Model: "secret-model-1"},
		{Name: "silas-tm", Nick: "Silas", Tool: "claude", Model: "secret-model-2"},
	} {
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(poolDir, "settings.json"), []byte(`{"bindings":[],"yolo":true,"vendors":{"claude":{"min":0,"max":2}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &agentpool.Pool{
		Dir: poolDir,
		Agents: []dispatch.Agent{
			{Name: "yara-tm", MemberID: "m-yara", Nick: "Yara", Tool: "claude", Model: "secret-model-1", Band: 4},
			{Name: "silas-tm", MemberID: "m-silas", Nick: "Silas", Tool: "claude", Model: "secret-model-2", Band: 4},
		},
		Backend: teamFakeBackend{
			start: func(_ context.Context, a dispatch.Agent) (agentpool.Session, error) {
				return agentpool.Session{ID: "sess-" + a.Name, Agent: a, State: "warm", LeasedAt: time.Now()}, nil
			},
			stop: func(context.Context, agentpool.Session) error { return nil },
		},
		Host: agentpool.Host{MemoryBytes: 1 << 32, DiskBytes: 1 << 32, CPU: 4, Measured: true},
	}
	prevOpen := teamPoolOpen
	teamPoolOpen = func() (*agentpool.Pool, error) { return p, nil }
	t.Cleanup(func() { teamPoolOpen = prevOpen })

	h, s := newBoardTestServer(t)
	s.requireLogin = false
	tok, err := s.sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}
	return h, s, &http.Cookie{Name: sessionCookie, Value: tok}, p
}

type teamFakeBackend struct {
	start func(context.Context, dispatch.Agent) (agentpool.Session, error)
	stop  func(context.Context, agentpool.Session) error
}

func (b teamFakeBackend) Start(ctx context.Context, a dispatch.Agent) (agentpool.Session, error) {
	return b.start(ctx, a)
}
func (b teamFakeBackend) Stop(ctx context.Context, s agentpool.Session) error { return b.stop(ctx, s) }
func (b teamFakeBackend) Probe(context.Context, agentpool.Session) error      { return nil }

func teamReq(h http.Handler, method, path, host, origin, body string, cookie *http.Cookie, relayed bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:5555"
	r.Host = host
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if relayed {
		r.Header.Set(coopauth.HdrForwardedPrefix, "/matrix/h/host/app/console")
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// A-141: /api/team requires the host's signed-in owner, exact Origin and Host,
// refuses relayed requests, and denies default paired phones read and write.
func TestTeamPageAuthAndScope(t *testing.T) {
	h, s, owner, _ := setupTeamTestEnv(t)

	// Own origin passes.
	if w := teamReq(h, http.MethodGet, "/api/team", "127.0.0.1:8080", "http://127.0.0.1:8080", "", owner, false); w.Code != http.StatusOK {
		t.Fatalf("owner GET /api/team = %d body=%s", w.Code, w.Body.String())
	}
	// Bad origin refused.
	if w := teamReq(h, http.MethodPost, "/api/team/add", "127.0.0.1:8080", "https://evil.example", `{"name":"yara-tm"}`, owner, false); w.Code != http.StatusForbidden {
		t.Fatalf("foreign origin POST = %d, want 403", w.Code)
	}
	// Rebinding Host refused.
	if w := teamReq(h, http.MethodGet, "/api/team", "rebind.evil:8080", "http://rebind.evil:8080", "", owner, false); w.Code != http.StatusForbidden {
		t.Fatalf("rebind Host GET = %d, want 403", w.Code)
	}
	// Relayed request refused.
	if w := teamReq(h, http.MethodGet, "/api/team", "127.0.0.1:8080", "", "", owner, true); w.Code != http.StatusForbidden {
		t.Fatalf("relayed GET = %d, want 403", w.Code)
	}

	// Default paired phone neither reads nor writes.
	if s.pairing == nil {
		s.pairing = newPairStore(filepath.Join(t.TempDir(), "pair.json"))
	}
	if err := s.pairing.mutate(func(st *pairState) error {
		now := time.Now()
		st.Grant = &grant{ID: "g1", Issued: now, Expires: now.Add(time.Hour)}
		st.Devices = append(st.Devices, device{ID: "phone-1", Grant: "g1", Scope: defaultDeviceScope, Issued: now, Expires: now.Add(time.Hour)})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tok, err := s.sessions.Mint(deviceSubject(currentOSUser(), "phone-1"))
	if err != nil {
		t.Fatal(err)
	}
	phone := &http.Cookie{Name: sessionCookie, Value: tok}
	if w := teamReq(h, http.MethodGet, "/api/team", "127.0.0.1:8080", "", "", phone, false); w.Code != http.StatusForbidden {
		t.Fatalf("default phone GET = %d, want 403", w.Code)
	}
	if w := teamReq(h, http.MethodPost, "/api/team/add", "127.0.0.1:8080", "", `{"name":"yara-tm"}`, phone, false); w.Code != http.StatusForbidden {
		t.Fatalf("default phone POST = %d, want 403", w.Code)
	}
}

// A-142: /api/team/add accepts only known addable members; no session token or
// lease token appears in any /api/team answer.
func TestTeamPageKnownMemberAndNoTokens(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)

	if w := teamReq(h, http.MethodPost, "/api/team/add", "127.0.0.1:8080", "http://127.0.0.1:8080", `{"name":"stranger"}`, owner, false); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown member add = %d, want 400 body=%s", w.Code, w.Body.String())
	}
	if w := teamReq(h, http.MethodPost, "/api/team/add", "127.0.0.1:8080", "http://127.0.0.1:8080", `{"name":"yara-tm"}`, owner, false); w.Code != http.StatusOK {
		t.Fatalf("known member add = %d body=%s", w.Code, w.Body.String())
	}
	sess, err := p.Lease(context.Background(), agentpool.Request{Member: "yara-tm", Role: "worker", Repo: t.TempDir(), Task: "Write notes"})
	if err != nil {
		t.Fatal(err)
	}
	w := teamReq(h, http.MethodGet, "/api/team", "127.0.0.1:8080", "", "", owner, false)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/team = %d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if sess.Lease != "" && strings.Contains(body, sess.Lease) {
		t.Fatalf("/api/team leaked lease token!")
	}
	if strings.Contains(body, owner.Value) {
		t.Fatalf("/api/team leaked session token!")
	}
	if strings.Contains(body, "secret-model-1") {
		t.Fatalf("/api/team leaked raw model name!")
	}
}

// A-143: Stop on /team/ ends the session of any working member (including one
// leased by an agent) through the pool's own Release so the record is right.
func TestTeamPageStopReleasesSession(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)

	if _, err := p.Bind(context.Background(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Lease(context.Background(), agentpool.Request{Member: "yara-tm", Role: "worker", Repo: t.TempDir(), Task: "Agent job"}); err != nil {
		t.Fatal(err)
	}
	if w := teamReq(h, http.MethodPost, "/api/team/stop", "127.0.0.1:8080", "http://127.0.0.1:8080", `{"name":"yara-tm"}`, owner, false); w.Code != http.StatusOK {
		t.Fatalf("POST /api/team/stop = %d body=%s", w.Code, w.Body.String())
	}
	_, sessions, err := p.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sessions {
		if s.Lease != "" {
			t.Fatalf("expected leased session released after stop, found %+v", s)
		}
	}
	w := teamReq(h, http.MethodGet, "/api/team", "127.0.0.1:8080", "", "", owner, false)
	var rec struct {
		Members []teamMemberView `json:"members"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	if len(rec.Members) != 1 || rec.Members[0].Working {
		t.Fatalf("expected Yara free after stop, got %+v", rec.Members)
	}
}

// A-145: loginReturn accepts /team/ on its fixed list.
func TestLoginReturnAllowsTeam(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/login?next=%2Fteam%2F", nil)
	if got := loginReturn(r); got != "/team/" {
		t.Fatalf("loginReturn(/team/) = %q, want /team/", got)
	}
	bad := httptest.NewRequest(http.MethodGet, "/login?next=https://evil.example", nil)
	if got := loginReturn(bad); got != "" {
		t.Fatalf("loginReturn(evil) = %q, want empty", got)
	}
}
