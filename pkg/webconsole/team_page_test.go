// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamctl"
)

// teamPoolReal is the console's own way to open the pool, for the test that
// must not use the fake one.
var teamPoolReal = teamPoolOpen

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
	if runtime.GOOS == "windows" {
		fakeClaude += ".exe"
	}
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
		{Name: "secret-model-1", Kind: fleet.ModelKindLocal, Band: 4},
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
	teamPoolReal = prevOpen
	teamPoolOpen = func(context.Context) (*agentpool.Pool, error) { return p, nil }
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
	// Rights for the chat are not rights for the team.
	if err := s.pairing.mutate(func(st *pairState) error {
		st.Devices[len(st.Devices)-1].Scope = []string{scopeTodayChatRead, scopeTodayChatWrite, "team"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if w := teamReq(h, http.MethodGet, "/api/team", "127.0.0.1:8080", "", "", phone, false); w.Code != http.StatusForbidden {
		t.Fatalf("chat phone reads the team = %d, want 403", w.Code)
	}
	if w := teamReq(h, http.MethodPost, "/api/team/add", "127.0.0.1:8080", "", `{"name":"yara-tm"}`, phone, false); w.Code != http.StatusForbidden {
		t.Fatalf("chat phone changes the team = %d, want 403", w.Code)
	}
	// Signed out: the link comes back to the Team page, not to Today.
	if w := teamReq(h, http.MethodGet, "/api/team", "127.0.0.1:8080", "", "", nil, false); !strings.Contains(w.Body.String(), "login?next=%2Fteam%2F") {
		t.Fatalf("sign-in link = %s", w.Body.String())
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
	if !strings.Contains(body, `"band":4`) {
		t.Fatalf("/api/team does not give the band: %s", body)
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

// The other tests bring their own pool. This one uses the console's own way to
// open it: Add and Remove must reach the member list of the real catalog, and
// only members the pool can run are offered.
func TestTeamPageOpensTheRealPool(t *testing.T) {
	h, _, owner, fake := setupTeamTestEnv(t)
	teamPoolOpen = teamPoolReal
	cat := fleet.New()
	if err := cat.SaveTool(fleet.Tool{Name: "mute-tm", CLI: fleet.ToolCLI{Binary: os.Args[0]}}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []fleet.Agent{
		{Name: "mute-member", Nick: "Mute", Tool: "mute-tm", Model: "secret-model-1"},
		{Name: "pool-copy", Nick: "Copy", Tool: "claude", Model: "secret-model-1", Ephemeral: true, ClonedFrom: "yara-tm"},
	} {
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}
	list := teamReq(h, http.MethodGet, "/api/team", "127.0.0.1:8080", "", "", owner, false).Body.String()
	if !strings.Contains(list, "yara-tm") || strings.Contains(list, "mute-member") || strings.Contains(list, "pool-copy") {
		t.Fatalf("offered members: %s", list)
	}
	const at, origin = "127.0.0.1:8080", "http://127.0.0.1:8080"
	if w := teamReq(h, http.MethodPost, "/api/team/add", at, origin, `{"name":"yara-tm"}`, owner, false); w.Code != http.StatusOK {
		t.Fatalf("add = %d %s", w.Code, w.Body.String())
	}
	bound := func() bool {
		b, err := os.ReadFile(filepath.Join(fake.Dir, "settings.json"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(b), "yara-tm")
	}
	if !bound() {
		t.Fatal("add did not reach the pool's settings")
	}
	if w := teamReq(h, http.MethodPost, "/api/team/stop", at, origin, `{"name":"yara-tm"}`, owner, false); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Yara is not working right now.") {
		t.Fatalf("stop of a free member = %d %s", w.Code, w.Body.String())
	}
	if w := teamReq(h, http.MethodPost, "/api/team/remove", at, origin, `{"name":"yara-tm"}`, owner, false); w.Code != http.StatusOK || bound() {
		t.Fatalf("remove = %d %s, still bound %v", w.Code, w.Body.String(), bound())
	}
}

// A stop that fails says so. "Not working" would tell the person it is over.
func TestTeamPageStopFailureIsNotHidden(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)
	b := p.Backend.(teamFakeBackend)
	b.stop = func(context.Context, agentpool.Session) error { return errors.New("process still there") }
	p.Backend = b
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Lease(t.Context(), agentpool.Request{Member: "yara-tm", Role: "worker", Repo: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	w := teamReq(h, http.MethodPost, "/api/team/stop", "127.0.0.1:8080", "http://127.0.0.1:8080", `{"name":"yara-tm"}`, owner, false)
	if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), "Could not stop Yara") {
		t.Fatalf("failed stop = %d %s", w.Code, w.Body.String())
	}
}

func todayProjectFixture(t *testing.T, h http.Handler, owner *http.Cookie) (string, string) {
	root := filepath.Join(os.Getenv("HOME"), "src", "demo")
	t.Setenv("TMPDIR", filepath.Join(os.Getenv("HOME"), "tmp"))
	if err := os.MkdirAll(os.TempDir(), 0700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{".git", "docs/sprint"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	root, _ = filepath.EvalSymlinks(root)
	t.Chdir(root)
	w := teamReq(h, "GET", "/api/today/chat/projects", "localhost", "http://localhost", "", owner, false)
	var projects []struct{ ID, Name string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &projects) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, project := range projects {
		if project.Name == "demo" && project.ID != "" {
			return project.ID, root
		}
	}
	t.Fatal(projects)
	return "", ""
}
func TestTodayStartSession(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	bad := teamReq(h, "POST", "/api/today/chat/session", "localhost", "http://localhost", `{"name":"yara-tm","task":"plan work","project":"../other"}`, owner, false)
	if bad.Code != 400 || !strings.Contains(bad.Body.String(), "project") {
		t.Fatal(bad.Code, bad.Body.String())
	}
	project, root := todayProjectFixture(t, h, owner)
	for _, tc := range []struct {
		cookie *http.Cookie
		member string
		want   int
	}{{nil, "yara-tm", 403}, {owner, "stranger", 400}, {owner, "yara-tm", 201}} {
		w := teamReq(h, "POST", "/api/today/chat/session", "localhost", "http://localhost", `{"project":"`+project+`","name":"`+tc.member+`","task":"plan work"}`, tc.cookie, false)
		if w.Code != tc.want || strings.Contains(w.Body.String(), "lease") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	xs, err := p.Sessions()
	if err != nil || len(xs) != 1 || xs[0].Request.Repo != root || xs[0].Yolo || xs[0].Request.Task != "plan work" {
		t.Fatal(xs, err)
	}
	w := teamReq(h, "GET", "/api/today/chat/messages", "localhost", "http://localhost", "", owner, false)
	if !strings.Contains(w.Body.String(), "member:yara-tm") {
		t.Fatal(w.Body.String())
	}
}

func TestTodayAgentLabel(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)
	cat := fleet.New()
	if err := cat.SaveModel(fleet.Model{Name: "secret-model-1", Kind: fleet.ModelKindLocal, Display: "Carbon", Band: 4}); err != nil {
		t.Fatal(err)
	}
	tool, _ := cat.Tool("claude")
	tool.Display = "Claude"
	if err := cat.SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	members, _, err := team.TeamMemberList()
	if err != nil {
		t.Fatal(err)
	}
	const want = "Yara · Claude · Carbon · L4"
	ok := false
	for _, m := range members {
		if m.Name == "yara-tm" && m.Level == 4 && m.Label == want {
			ok = true
		}
	}
	if !ok {
		t.Fatal(members)
	}
	w := teamReq(h, "GET", "/api/team", "localhost", "http://localhost", "", owner, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), want) || strings.Contains(w.Body.String(), "secret-model-1") {
		t.Fatal(w.Body.String())
	}
	if label := fleet.Labels()("unknown"); label.Text() != "unknown" {
		t.Fatal(label)
	}
}

// No sprint and no folder: the server's first project folder, or a private
// folder of bashy's own when the computer has none.
func TestTodayStartWithoutSprint(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	old := todayFolders
	t.Cleanup(func() { todayFolders = old })
	start := func() string {
		t.Helper()
		w := teamReq(h, "POST", "/api/today/chat/session", "localhost", "http://localhost", `{"name":"yara-tm","task":"say hello"}`, owner, false)
		if w.Code != 201 {
			t.Fatal(w.Code, w.Body.String())
		}
		xs, err := p.Sessions()
		if err != nil || len(xs) != 1 || xs[0].Request.Sprint != 0 {
			t.Fatal(xs, err)
		}
		if err := p.Release(t.Context(), xs[0].Lease); err != nil {
			t.Fatal(err)
		}
		return xs[0].Request.Repo
	}
	first := t.TempDir()
	todayFolders = func() []string { return []string{first, t.TempDir()} }
	if got := start(); got != first {
		t.Fatalf("started in %q, want the first project folder %q", got, first)
	}
	todayFolders = func() []string { return nil }
	want := filepath.Join(os.Getenv("BASHY_HOME"), "today", "work")
	if got := start(); got != want {
		t.Fatalf("started in %q, want bashy's own folder %q", got, want)
	}
	if st, err := os.Stat(want); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("own folder %v %v", st, err)
	}
}

func TestBackgroundWindowLocalOnly(t *testing.T) {
	h, s, owner, _ := setupTeamTestEnv(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	c := room.Card{ID: "launch", Mode: "oneshot", Member: "yara-tm", Nick: "Yara", Tool: "fixture", PID: os.Getpid(), LogPath: filepath.Join(t.TempDir(), "child")}
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	defer room.Leave(c.ID)
	live, ok := room.PeekMember(c.ID)
	if !ok {
		t.Fatal("missing fixture")
	}
	key := team.WindowKey(live)
	_, phone := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite, "today")
	local := httptest.NewRequest("GET", "http://127.0.0.1:22786/api/team", nil)
	local.RemoteAddr = "127.0.0.1:50001"
	local = local.WithContext(context.WithValue(local.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 22786}))
	local.AddCookie(owner)
	for _, r := range []*http.Request{local, managedPhoneReq("GET", "/api/team", "", phone)} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out struct{ Background []struct{ Window string } }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		if r == local {
			if len(out.Background) != 1 || out.Background[0].Window != key || key == "" {
				t.Fatal("missing exact child", out.Background)
			}
		} else if len(out.Background) != 0 {
			t.Fatal("background window offered to phone")
		}
	}
}

func TestTeamNamedActions(t *testing.T) {
	h, s, owner, p := setupTeamTestEnv(t)
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	_, phone := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite, "today")
	const host = "127.0.0.1:8080"
	const path = "/api/team/action"
	const body = `{"name":"yara-tm","action":"status"}`
	for _, tc := range []struct {
		cookie       *http.Cookie
		origin, body string
		code         int
	}{
		{owner, "http://" + host, body, 200},
		{owner, "https://other.example", body, 403},
		{nil, "http://" + host, body, 403},
		{owner, "http://" + host, `{"name":"","action":"stop"}`, 400},
		{owner, "http://" + host, `{"name":"yara-tm","action":"restart"}`, 400},
	} {
		r := httptest.NewRequest("POST", "http://"+host+path, strings.NewReader(tc.body))
		r.RemoteAddr = "127.0.0.1:44444"
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8080}))
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Content-Type", "application/json")
		if tc.cookie != nil {
			r.AddCookie(tc.cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Errorf("%s %d wanted %d: %s", tc.origin, w.Code, tc.code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, managedPhoneReq("POST", path, body, phone))
	if w.Code != 403 {
		t.Fatal("phone action", w.Code)
	}
}

func TestNamedActionReturnsBeforeCompletion(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	old := namedAction
	defer func() { namedAction = old }()
	release := make(chan struct{})
	finished := make(chan struct{})
	namedAction = func(ctx context.Context, verb, name string) (teamctl.Result, error) {
		defer close(finished)
		select {
		case <-release:
		case <-time.After(time.Second):
		}
		return teamctl.Result{Messages: []string{"fixture complete"}}, nil
	}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:44444"
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8080}))
		r.Header.Set("Origin", "http://127.0.0.1:8080")
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(owner)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := request("POST", "/api/team/action", `{"name":"yara-tm","action":"start"}`)
	pending := request("GET", "/api/team", "").Body.String()
	close(release)
	if w.Code != 202 || !strings.Contains(pending, "Starting") {
		t.Fatal(w.Code, w.Body.String())
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("missing action")
	}
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if strings.Contains(request("GET", "/api/team", "").Body.String(), "fixture complete") {
			return
		}
	}
	t.Fatal("result not visible")
}
func TestLiveAssistantPoolLaunch(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)
	for _, key := range []string{"BASHY_ROOM_DIR", "BASHY_MB_DIR", "BASHY_MEET_DIR", "BASHY_AGENT_MEMORY_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	if _, err := team.AssignAssistant(currentOSUser(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	backend := p.Backend.(teamFakeBackend)
	start := backend.start
	launches := 0
	backend.start = func(ctx context.Context, a dispatch.Agent) (agentpool.Session, error) {
		launches++
		sess, err := start(ctx, a)
		if err != nil {
			return sess, err
		}
		return sess, room.Join(room.Card{ID: sess.ID, Member: a.Name, Mode: "interactive", PID: os.Getpid(), CtlSock: "fixture", Caps: []string{chat.SteerInboxPrefix + "chat-steer-pool"}})
	}
	p.Backend = backend
	for _, id := range []string{"first", "second"} {
		w := teamReq(h, "POST", "/api/today/chat/messages", "localhost", "http://localhost", `{"seat":"assistant","id":"`+id+`","text":"`+id+`"}`, owner, false)
		if w.Code != 202 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
	posts, _, _, err := bus.Unseen("chat-steer-pool", 10)
	if err != nil || launches != 1 || len(posts) != 2 || !strings.Contains(posts[0].Body, "reply first") || !strings.Contains(posts[1].Body, "reply second") {
		t.Fatal(launches, posts, err)
	}
}

func TestBriefRestoredAssistant(t *testing.T) {
	h, _, owner, p := setupTeamTestEnv(t)
	for _, key := range []string{"BASHY_ROOM_DIR", "BASHY_MB_DIR", "BASHY_MEET_DIR", "BASHY_AGENT_MEMORY_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	if _, err := team.AssignAssistant(currentOSUser(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	old, open := restoreBriefAssistant, teamPoolOpen
	t.Cleanup(func() { restoreBriefAssistant = old; teamPoolOpen = open })
	teamPoolOpen = func(context.Context) (*agentpool.Pool, error) { t.Fatal("attempted a fresh launch"); return nil, nil }
	calls := 0
	restoreBriefAssistant = func(_ context.Context, name string) (bool, error) {
		calls++
		if name != "yara-tm" {
			t.Fatal(name)
		}
		if calls == 1 {
			return false, errors.New("restore failed")
		}
		return true, room.Join(room.Card{ID: "back", Member: name, Mode: "interactive", PID: os.Getpid(), CtlSock: "fixture", Caps: []string{chat.SteerInboxPrefix + "chat-steer-back"}})
	}
	for _, want := range []int{409, 202, 202} {
		w := teamReq(h, "POST", "/api/today/chat/messages", "localhost", "http://localhost", `{"seat":"assistant","text":"hello"}`, owner, false)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	posts, _, _, err := bus.Unseen("chat-steer-back", 10)
	if err != nil || calls != 2 || len(posts) != 2 {
		t.Fatal(calls, posts, err)
	}
}

func TestMemberPreviewHidesSuppressedSensitiveProse(t *testing.T) {
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	log := filepath.Join(t.TempDir(), "screen")
	card := room.Card{
		ID:      "preview-sensitive",
		Member:  "yara-tm",
		Mode:    "interactive",
		PID:     os.Getpid(),
		LogPath: log,
		Cols:    80,
		Rows:    24,
		Caps:    []string{room.CapKeyboardControl},
	}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(card.ID) })
	live, _ := room.PeekMember(card.ID)
	key := team.WindowKey(live)

	// Real credential prompt shows redacted sign-in notice.
	if err := os.WriteFile(log, []byte("Password:\n>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := memberPreview(key); got != "Sign in at the terminal." {
		t.Fatalf("real sign-in preview = %q, want Sign in at the terminal.", got)
	}

	// Suppressed ordinary sensitive prose above empty composer must stay hidden in Team preview.
	for _, screen := range []string{
		"Has the computer shown any\npassword or login keychain window since restarting? If you answer no SYNTH-PREV-1\n❯\nesc to interrupt",
		"The token was rotated SYNTH-PREV-2.\n❯\n? for shortcuts",
		"The API key was rotated SYNTH-PREV-3.\nDone.\nWorked for 2s\n❯\n? for shortcuts",
	} {
		if err := os.WriteFile(log, []byte(screen), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := memberPreview(key); got != "" {
			t.Fatalf("suppressed sensitive preview leaked %q for %q", got, screen)
		}
	}

	// Ordinary non-sensitive terminal output still previews normally.
	if err := os.WriteFile(log, []byte("Checking red flowers\n❯\n? for shortcuts\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := memberPreview(key); !strings.Contains(got, "Checking red flowers") {
		t.Fatalf("normal preview = %q, want Checking red flowers", got)
	}
}
