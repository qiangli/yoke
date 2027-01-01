// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/llmbudget"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

func newTodayChatTestServer(t *testing.T) (http.Handler, *server, *http.Cookie) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", filepath.Join(tmp, ".bashy"))
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	t.Setenv("USER", currentOSUser())

	holder := "fake-assistant"
	prev := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "assistant", Topic: "assistant.host", Holder: holder}}
	}
	t.Cleanup(func() { bus.HostRoles = prev })

	h, s := newBoardTestServer(t)
	s.requireLogin = false
	owner := currentOSUser()
	tok, err := s.sessions.Mint(owner)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: sessionCookie, Value: tok}
	return h, s, cookie
}

func isolateAssistantMeter(t *testing.T, bashyHome string) {
	t.Helper()
	// The default meter captures HOME at package init, before this fixture.
	// Keep the fake agent on a real meter private to this test.
	t.Setenv("BASHY_LLM_BUDGET_STATE", filepath.Join(bashyHome, "llm-budget.json"))
	t.Cleanup(llmbudget.SetDefault(llmbudget.DefaultFromEnv()))
}

// A-05..A-08 exercised through the console's REAL http.Handler.
func TestTodayChatRealHandlerSecurity(t *testing.T) {
	isolateNeedsStore(t)
	h, s, ownerCookie := newTodayChatTestServer(t)
	isolateAssistantMeter(t, t.TempDir())

	doReq := func(method, path, host, origin, body string, cookie *http.Cookie, relayed bool) *httptest.ResponseRecorder {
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

	// A-05: own origin passes; foreign origin, other loopback port, null origin refused.
	if w := doReq(http.MethodGet, "/api/today/chat/messages", "127.0.0.1:8080", "http://127.0.0.1:8080", "", ownerCookie, false); w.Code != http.StatusOK {
		t.Fatalf("A-05 own origin GET = %d body=%s", w.Code, w.Body.String())
	}
	for _, badOrigin := range []string{"https://evil.example", "http://127.0.0.1:9999", "null", "https://127.0.0.1:8080"} {
		w := doReq(http.MethodPost, "/api/today/chat/messages", "127.0.0.1:8080", badOrigin, `{"text":"hi"}`, ownerCookie, false)
		if w.Code != http.StatusForbidden {
			t.Fatalf("A-05 bad origin %q = %d, want 403", badOrigin, w.Code)
		}
	}

	// A-06: rebinding Host refused even when Origin matches Host.
	if w := doReq(http.MethodPost, "/api/today/chat/messages", "rebind.evil:8080", "http://rebind.evil:8080", `{"text":"hi"}`, ownerCookie, false); w.Code != http.StatusForbidden {
		t.Fatalf("A-06 rebinding Host = %d, want 403", w.Code)
	}

	liveChatFixture(t, "fake-assistant")
	// A-07: query/fragment target/token/agent/human ignored; still posts to assistant seat.
	if w := doReq(http.MethodPost, "/api/today/chat/messages?target=http://evil&token=bad&agent=steward&human=root", "127.0.0.1:8080", "http://127.0.0.1:8080", `{"text":"hello assistant"}`, ownerCookie, false); w.Code != http.StatusAccepted {
		t.Fatalf("A-07 POST = %d body=%s", w.Code, w.Body.String())
	}

	if posts, _, _, err := bus.Unseen("chat-steer-fixture", 10); err != nil || len(posts) != 1 {
		t.Fatal(posts, err)
	}
	if w := doReq("POST", "/api/today/chat/stop", "127.0.0.1:8080", "http://127.0.0.1:8080", `{"id":"wrong","window":"stale"}`, ownerCookie, false); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}

	// A-08: paired device scope enforcement through real pairing store.
	if s.pairing == nil {
		s.pairing = newPairStore(filepath.Join(t.TempDir(), "pair.json"))
	}
	mintDevice := func(id string, scopes []string) *http.Cookie {
		t.Helper()
		if err := s.pairing.mutate(func(st *pairState) error {
			now := time.Now()
			if st.Grant == nil {
				st.Grant = &grant{ID: "g1", Issued: now, Expires: now.Add(time.Hour)}
			}
			st.Devices = append(st.Devices, device{ID: id, Grant: st.Grant.ID, Scope: scopes, Issued: now, Expires: now.Add(time.Hour)})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		tok, err := s.sessions.Mint(deviceSubject(currentOSUser(), id))
		if err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: sessionCookie, Value: tok}
	}
	defDev := mintDevice("dev-default", defaultDeviceScope)
	readDev := mintDevice("dev-read", []string{"today.chat.read"})
	bothDev := mintDevice("dev-both", []string{"today.chat.read", "today.chat.write"})

	if w := doReq(http.MethodGet, "/api/today/chat/messages", "127.0.0.1:8080", "", "", defDev, false); w.Code != http.StatusForbidden {
		t.Fatalf("A-08 default device GET = %d, want 403", w.Code)
	}
	if w := doReq(http.MethodPost, "/api/today/chat/messages", "127.0.0.1:8080", "", `{"text":"hi"}`, defDev, false); w.Code != http.StatusForbidden {
		t.Fatalf("A-08 default device POST = %d, want 403", w.Code)
	}
	if w := doReq(http.MethodGet, "/api/today/chat/messages", "127.0.0.1:8080", "", "", readDev, false); w.Code != http.StatusOK {
		t.Fatalf("A-08 read device GET = %d, want 200 body=%s", w.Code, w.Body.String())
	}
	if w := doReq(http.MethodPost, "/api/today/chat/messages", "127.0.0.1:8080", "", `{"text":"hi"}`, readDev, false); w.Code != http.StatusForbidden {
		t.Fatalf("A-08 read device POST = %d, want 403", w.Code)
	}
	if w := doReq(http.MethodGet, "/api/today/chat/messages", "127.0.0.1:8080", "", "", bothDev, true); w.Code != http.StatusForbidden {
		t.Fatalf("A-08 relayed GET with both grants = %d, want 403", w.Code)
	}
	if w := doReq(http.MethodPost, "/api/today/chat/messages", "127.0.0.1:8080", "", `{"text":"hi"}`, bothDev, true); w.Code != http.StatusForbidden {
		t.Fatalf("A-08 relayed POST with both grants = %d, want 403", w.Code)
	}

	// The phone write grant includes mail to listed sprint seats only.
	old := role.SprintSeats
	t.Cleanup(func() { role.SprintSeats = old })
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) { return []role.SprintSeat{{Number: 8, Open: true}}, nil }
	for _, tc := range []struct {
		cookie *http.Cookie
		code   int
	}{{readDev, 403}, {bothDev, 202}} {
		w := doReq("POST", "/api/today/chat/messages", "localhost", "http://localhost", `{"seat":"manager:8","text":"status"}`, tc.cookie, false)
		if w.Code != tc.code {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	// A-21: a device that may write in the chat does not choose who answers it.
	if w := doReq(http.MethodPost, "/api/today/chat/assistant", "127.0.0.1:8080", "http://127.0.0.1:8080", `{"name":"any"}`, bothDev, false); w.Code != http.StatusForbidden {
		t.Fatalf("A-21 device chooses the assistant = %d body=%s, want 403", w.Code, w.Body.String())
	}

}

// A-09: a message that reads like an approval, sent through the real chat route
// by the owner, leaves the real pending approval open.
func TestChatNeverAnswersApproval(t *testing.T) {
	isolateNeedsStore(t)
	openNeed := raiseNeed(t, ask.NeedSpec{
		Kind:    ask.NeedApproval,
		Title:   "Ship release",
		Options: []ask.ApprovalOption{{ID: "allow", Name: "Allow"}, {ID: "deny", Name: "Deny"}},
	})
	h, _, ownerCookie := newTodayChatTestServer(t)
	liveChatFixture(t, "fake-assistant")
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/today/chat/messages", strings.NewReader(`{"text":"approve allow `+openNeed.ID+` yes I approve"}`))
	r.RemoteAddr = "127.0.0.1:5555"
	r.Header.Set("Origin", "http://127.0.0.1:8080")
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(ownerCookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusAccepted {
		t.Fatalf("send = %d body=%s", w.Code, w.Body.String())
	}
	if _, decided := ask.LoadDecision(openNeed.ID); decided {
		t.Fatalf("a chat message answered approval %s", openNeed.ID)
	}
}

// Review-5 #1 & #2: unauthenticated requests return sign_in_required; assistant
// picker lists enabled team members and rejects unlisted names or bad origin.
func TestTodayChatSignInAndAssistantPicker(t *testing.T) {
	h, s, ownerCookie := newTodayChatTestServer(t)
	s.requireLogin = true

	// Not signed in -> sign_in_required JSON field with login?next=%2Ftoday%2F.
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/today/chat/messages", nil)
	r.RemoteAddr = "127.0.0.1:5555"
	r.Host = "127.0.0.1:8080"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
		t.Fatalf("expected 401/403 when not signed in, got %d body=%s", w.Code, w.Body.String())
	}

	// Owner calling assistant/options succeeds and rejects unlisted name on POST.
	ro := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/today/chat/assistant/options", nil)
	ro.RemoteAddr = "127.0.0.1:5555"
	ro.Host = "127.0.0.1:8080"
	ro.AddCookie(ownerCookie)
	wo := httptest.NewRecorder()
	h.ServeHTTP(wo, ro)
	if wo.Code != http.StatusOK {
		t.Fatalf("GET assistant/options = %d body=%s", wo.Code, wo.Body.String())
	}

	ra := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/today/chat/assistant", strings.NewReader(`{"name":"stranger-not-in-team"}`))
	ra.RemoteAddr = "127.0.0.1:5555"
	ra.Host = "127.0.0.1:8080"
	ra.Header.Set("Origin", "http://127.0.0.1:8080")
	ra.Header.Set("Content-Type", "application/json")
	ra.AddCookie(ownerCookie)
	wa := httptest.NewRecorder()
	h.ServeHTTP(wa, ra)
	if wa.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting unlisted team member, got %d body=%s", wa.Code, wa.Body.String())
	}

	// Cross-origin POST to assistant picker is refused.
	rc := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/today/chat/assistant", strings.NewReader(`{"name":"any"}`))
	rc.RemoteAddr = "127.0.0.1:5555"
	rc.Host = "127.0.0.1:8080"
	rc.Header.Set("Origin", "https://evil.example")
	rc.Header.Set("Content-Type", "application/json")
	rc.AddCookie(ownerCookie)
	wc := httptest.NewRecorder()
	h.ServeHTTP(wc, rc)
	if wc.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin assistant assign, got %d body=%s", wc.Code, wc.Body.String())
	}
}

func TestTodaySeatGate(t *testing.T) {
	isolateNeedsStore(t)
	h, _, cookie := newTodayChatTestServer(t)
	for _, signed := range []bool{false, true} {
		r := httptest.NewRequest("POST", "http://localhost/api/today/chat/messages", strings.NewReader(`{"seat":"socket","text":"yes"}`))
		r.Header.Set("Origin", "http://localhost")
		if signed {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if signed && w.Code != 400 || !signed && w.Code != 403 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

// A-51: Sign in opens the assistant tool's own sign-in, on this computer, for
// the owner only.
func TestTodayAssistantSignIn(t *testing.T) {
	h, _, owner := newTodayChatTestServer(t)
	seat := filepath.Join(os.Getenv("BASHY_HOME"), "team", "roles.json")
	if err := os.MkdirAll(filepath.Dir(seat), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seat, []byte(`{"assistant":"claude-opus5.6"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if holder, _ := team.CurrentAssistant(); holder != "claude-opus5.6" {
		t.Fatalf("assistant = %q", holder)
	}
	var ran [][]string
	old := startAssistantSignIn
	t.Cleanup(func() { startAssistantSignIn = old })
	startAssistantSignIn = func(bin string, args []string) error {
		ran = append(ran, append([]string{filepath.Base(bin)}, args...))
		return nil
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	post := func(origin string, c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/today/chat/assistant/signin", nil)
		r.RemoteAddr = "127.0.0.1:5555"
		r.Header.Set("Origin", origin)
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := post("https://evil.example", owner); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin = %d %s", w.Code, w.Body)
	}
	if w := post("http://127.0.0.1:8080", nil); w.Code < 400 {
		t.Fatalf("not signed in = %d %s", w.Code, w.Body)
	}
	if len(ran) != 0 {
		t.Fatalf("a refused request started %v", ran)
	}
	if w := post("http://127.0.0.1:8080", owner); w.Code != http.StatusAccepted || len(ran) != 1 || strings.Join(ran[0], " ") != "claude auth login" {
		t.Fatalf("owner = %d %s, started %v", w.Code, w.Body, ran)
	}
}

func TestTodayFailure(t *testing.T) {
	for cause, want := range map[string]string{"deadline exceeded: private": "timed out", "rate limit private": "limit", "private": "stopped", "Not logged in private /login": "signed out"} {
		text := meet.TodayFailure(cause)
		if !strings.Contains(text, want) || strings.Contains(text, "private") || !strings.Contains(strings.ToLower(text), "try again") {
			t.Fatal(text)
		}
	}
}

func liveChatFixture(t *testing.T, name string) {
	t.Helper()
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "dhnt:person/owner")
	t.Setenv("BASHY_AGENT", "")
	cmd := team.NewTeamCmd()
	cmd.SetArgs([]string{"assign", "assistant", "--to", name})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if err := room.Join(room.Card{ID: "fixture-session", Member: name, Mode: "interactive", PID: os.Getpid(), CtlSock: "fixture", Caps: []string{chat.SteerInboxPrefix + "chat-steer-fixture"}}); err != nil {
		t.Fatal(err)
	}
}

// A-247: A direct one-to-one chat keeps its existing launch authority across
// the console's real direct handlers (assistant auto-launch, attended and
// unattended owner member starts, and mounted 1:1 DM turns) using synthetic
// stand-ins only and zero real vendor launches.
func TestDirectTurnAuthorityUnchanged(t *testing.T) {
	isolateNeedsStore(t)
	h, _, owner, p := setupTeamTestEnv(t)
	for _, key := range []string{"XDG_RUNTIME_DIR", "BASHY_ROOM_DIR", "BASHY_MB_DIR", "BASHY_MEET_DIR", "BASHY_AGENT_MEMORY_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	t.Setenv("BASHY_READONLY", "")
	t.Setenv(meet.ReadOnlyTurnsEnv, "")
	isolateAssistantMeter(t, os.Getenv("BASHY_HOME"))

	oldRestore := restoreBriefAssistant
	restoreBriefAssistant = func(context.Context, string) (bool, error) { return false, nil }
	t.Cleanup(func() { restoreBriefAssistant = oldRestore })

	// Configure the synthetic stand-in tool in the isolated catalog with both
	// unattended and read-only flags so resolved argv proves neither read-only
	// restriction nor unintended widening leaks into 1:1 launches.
	cat := fleet.New()
	existing, ok := cat.Tool("claude")
	if !ok {
		t.Fatal("missing synthetic claude tool in test catalog")
	}
	standInTool := fleet.Tool{
		Name: "claude",
		Kind: fleet.ToolKindCLI,
		CLI: fleet.ToolCLI{
			Binary: existing.CLI.Binary,
			Launch: fleet.ToolLaunch{
				Exec:      existing.CLI.Binary + " -p --model {model} --dangerously-skip-permissions {prompt}",
				SteerExec: existing.CLI.Binary + " --model {model} --dangerously-skip-permissions",
				Unsafe: fleet.ToolUnsafe{
					Canonical:    "--dangerously-skip-permissions",
					ReadOnlyArgs: []string{"--permission-mode", "plan", "--disallowedTools=Bash,Edit,Write,NotebookEdit"},
				},
			},
		},
	}
	if err := cat.SaveTool(standInTool); err != nil {
		t.Fatal(err)
	}
	roProbe, err := agentlaunch.Resolve("yara-tm", agentlaunch.Options{
		ReadOnly:      true,
		Containerized: func() bool { return false },
	})
	if err != nil || !slices.Contains(roProbe.Args, "--permission-mode") || !slices.Contains(roProbe.Args, "plan") || !slices.Contains(roProbe.Args, "--disallowedTools=Bash,Edit,Write,NotebookEdit") {
		t.Fatalf("synthetic stand-in ReadOnly probe did not emit read-only args: args=%v err=%v", roProbe.Args, err)
	}

	for _, name := range []string{"yara-tm", "silas-tm"} {
		if _, err := p.Bind(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := team.AssignAssistant(currentOSUser(), "yara-tm"); err != nil {
		t.Fatal(err)
	}

	type recordedDirectLaunch struct {
		member  string
		yolo    bool
		project string
		args    []string
	}
	var launches []recordedDirectLaunch
	backend := p.Backend.(teamFakeBackend)
	baseStart := backend.start
	backend.start = func(ctx context.Context, a dispatch.Agent) (agentpool.Session, error) {
		yolo := agentpool.Yolo(ctx)
		project := agentpool.TodayProject(ctx)
		// Mirrors resources.poolBackend.Start -> `bashy chat -i --agent <id>`
		// (--yolo when yolo else --no-yolo, never --read-only).
		lnch, err := agentlaunch.Resolve(a.Name, agentlaunch.Options{
			Steer:         true,
			ReadOnly:      false,
			Attended:      true,
			AllowUnsafe:   yolo,
			DenyUnsafe:    !yolo,
			Containerized: func() bool { return false },
		})
		if err != nil {
			return agentpool.Session{}, err
		}
		launches = append(launches, recordedDirectLaunch{
			member:  a.Name,
			yolo:    yolo,
			project: project,
			args:    slices.Clone(lnch.Args),
		})
		sess, err := baseStart(ctx, a)
		if err != nil {
			return sess, err
		}
		inbox := fmt.Sprintf("chat-steer-%s-%d", a.Name, len(launches))
		err = room.Join(room.Card{
			ID:      sess.ID,
			Member:  a.Name,
			Mode:    "interactive",
			PID:     os.Getpid(),
			CtlSock: "fixture",
			Caps:    []string{chat.SteerInboxPrefix + inbox},
		})
		return sess, err
	}
	baseStop := backend.stop
	backend.stop = func(ctx context.Context, s agentpool.Session) error {
		room.Leave(s.ID)
		return baseStop(ctx, s)
	}
	p.Backend = backend

	assertNotReadOnlyArgs := func(label string, args []string) {
		t.Helper()
		for _, forbidden := range []string{"--permission-mode", "plan", "--disallowedTools=Bash,Edit,Write,NotebookEdit"} {
			if slices.Contains(args, forbidden) {
				t.Fatalf("%s unexpectedly received group read-only flag %q in args %v", label, forbidden, args)
			}
		}
	}

	// 1) Direct 1:1 assistant chat via POST /api/today/chat/messages auto-starts
	// attended (Yolo=false, ReadOnly=false) and steers follow-ups into the same session.
	for _, id := range []string{"asst-1", "asst-2"} {
		w := teamReq(h, http.MethodPost, "/api/today/chat/messages", "localhost", "http://localhost",
			`{"seat":"assistant","id":"`+id+`","text":"hello `+id+`"}`, owner, false)
		if w.Code != http.StatusAccepted {
			t.Fatalf("assistant POST %s = %d %s", id, w.Code, w.Body.String())
		}
	}
	if len(launches) != 1 {
		t.Fatalf("expected 1 assistant launch, got %d: %+v", len(launches), launches)
	}
	if launches[0].member != "yara-tm" || launches[0].yolo {
		t.Fatalf("assistant launch authority changed: %+v", launches[0])
	}
	assertNotReadOnlyArgs("assistant 1:1 launch", launches[0].args)
	if slices.Contains(launches[0].args, "--dangerously-skip-permissions") {
		t.Fatalf("assistant 1:1 launch unexpectedly kept unattended flag: %v", launches[0].args)
	}
	posts, _, _, err := bus.Unseen("chat-steer-yara-tm-1", 10)
	if err != nil || len(posts) != 2 || !strings.Contains(posts[0].Body, "reply asst-1") || !strings.Contains(posts[1].Body, "reply asst-2") {
		t.Fatalf("assistant steered posts = %+v, err=%v", posts, err)
	}
	if w := teamReq(h, http.MethodPost, "/api/team/stop", "localhost", "http://localhost", `{"name":"yara-tm"}`, owner, false); w.Code != http.StatusOK {
		t.Fatalf("stop yara-tm = %d %s", w.Code, w.Body.String())
	}

	// 2) Direct 1:1 member start via POST /api/today/chat/session keeps attended
	// authority by default (unattended=false -> Yolo=false, ReadOnly=false).
	project, root := todayProjectFixture(t, h, owner)
	if w := teamReq(h, http.MethodPost, "/api/today/chat/session", "localhost", "http://localhost",
		`{"project":"`+project+`","name":"yara-tm","task":"inspect code"}`, owner, false); w.Code != http.StatusCreated {
		t.Fatalf("attended member start = %d %s", w.Code, w.Body.String())
	}
	if w := teamReq(h, http.MethodPost, "/api/today/chat/messages", "localhost", "http://localhost",
		`{"seat":"member:yara-tm","id":"mem-1","text":"please inspect"}`, owner, false); w.Code != http.StatusAccepted {
		t.Fatalf("attended member message = %d %s", w.Code, w.Body.String())
	}
	if len(launches) != 2 || launches[1].member != "yara-tm" || launches[1].yolo || launches[1].project != root {
		t.Fatalf("attended member launch authority changed: %+v (want root=%q)", launches, root)
	}
	assertNotReadOnlyArgs("attended member 1:1 launch", launches[1].args)
	if slices.Contains(launches[1].args, "--dangerously-skip-permissions") {
		t.Fatalf("attended member 1:1 launch unexpectedly kept unattended flag: %v", launches[1].args)
	}
	if posts, _, _, err = bus.Unseen("chat-steer-yara-tm-2", 10); err != nil || len(posts) != 1 || !strings.Contains(posts[0].Body, "reply mem-1") {
		t.Fatalf("attended member steered posts = %+v, err=%v", posts, err)
	}

	// 3) Direct 1:1 member start with explicit owner unattended consent
	// (unattended=true) keeps unattended write authority (Yolo=true, ReadOnly=false).
	if w := teamReq(h, http.MethodPost, "/api/today/chat/session", "localhost", "http://localhost",
		`{"project":"`+project+`","name":"silas-tm","task":"apply patch","unattended":true}`, owner, false); w.Code != http.StatusCreated {
		t.Fatalf("unattended member start = %d %s", w.Code, w.Body.String())
	}
	if w := teamReq(h, http.MethodPost, "/api/today/chat/messages", "localhost", "http://localhost",
		`{"seat":"member:silas-tm","id":"mem-2","text":"apply the patch"}`, owner, false); w.Code != http.StatusAccepted {
		t.Fatalf("unattended member message = %d %s", w.Code, w.Body.String())
	}
	if len(launches) != 3 || launches[2].member != "silas-tm" || !launches[2].yolo || launches[2].project != root {
		t.Fatalf("unattended member launch authority changed: %+v (want root=%q)", launches, root)
	}
	assertNotReadOnlyArgs("unattended member 1:1 launch", launches[2].args)
	if !slices.Contains(launches[2].args, "--dangerously-skip-permissions") {
		t.Fatalf("unattended member 1:1 launch lost --dangerously-skip-permissions: %v", launches[2].args)
	}
	if posts, _, _, err = bus.Unseen("chat-steer-silas-tm-3", 10); err != nil || len(posts) != 1 || !strings.Contains(posts[0].Body, "reply mem-2") {
		t.Fatalf("unattended member steered posts = %+v, err=%v", posts, err)
	}
	for _, name := range []string{"yara-tm", "silas-tm"} {
		if w := teamReq(h, http.MethodPost, "/api/team/stop", "localhost", "http://localhost", `{"name":"`+name+`"}`, owner, false); w.Code != http.StatusOK {
			t.Fatalf("stop %s = %d %s", name, w.Code, w.Body.String())
		}
	}

	// 4) Direct 1:1 DM route mounted at /meet/api/dms/{agent}/messages keeps its
	// existing turn authority (ReadOnly=false, AllowUnsafe=true by default; and
	// still honors BASHY_MEET_READONLY=1).
	dmOpts := make(chan chat.Options, 2)
	restoreDM := meet.RelayDMInvokeForTest(func(_ context.Context, opt chat.Options, _ chat.Runner) (chat.Result, error) {
		dmOpts <- opt
		return chat.Result{Output: "synthetic direct answer: " + opt.Instruction}, nil
	})
	t.Cleanup(restoreDM)

	awaitDMTurn := func(tag, wantSnippet string) chat.Options {
		t.Helper()
		var got chat.Options
		select {
		case got = <-dmOpts:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: timed out waiting for synthetic 1:1 DM turn", tag)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			w := teamReq(h, http.MethodGet, "/meet/api/dms/silas-tm", "127.0.0.1:8080", "http://127.0.0.1:8080", "", owner, false)
			if w.Code == http.StatusOK && strings.Contains(w.Body.String(), wantSnippet) {
				return got
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s: synthetic 1:1 DM reply %q never recorded", tag, wantSnippet)
		return got
	}

	if w := teamReq(h, http.MethodPost, "/meet/api/dms/silas-tm/messages", "127.0.0.1:8080", "http://127.0.0.1:8080",
		`{"text":"first direct dm"}`, owner, false); w.Code != http.StatusAccepted {
		t.Fatalf("POST /meet/api/dms/silas-tm/messages = %d %s", w.Code, w.Body.String())
	}
	firstDM := awaitDMTurn("default 1:1 DM", "first direct dm")
	if firstDM.ReadOnly || !firstDM.AllowUnsafe {
		t.Fatalf("default 1:1 DM authority = (ReadOnly=%v, AllowUnsafe=%v), want (false, true)", firstDM.ReadOnly, firstDM.AllowUnsafe)
	}

	t.Setenv(meet.ReadOnlyTurnsEnv, "1")
	if w := teamReq(h, http.MethodPost, "/meet/api/dms/silas-tm/messages", "127.0.0.1:8080", "http://127.0.0.1:8080",
		`{"text":"readonly env direct dm"}`, owner, false); w.Code != http.StatusAccepted {
		t.Fatalf("POST /meet/api/dms/silas-tm/messages (readonly env) = %d %s", w.Code, w.Body.String())
	}
	roDM := awaitDMTurn("BASHY_MEET_READONLY 1:1 DM", "readonly env direct dm")
	if !roDM.ReadOnly || roDM.AllowUnsafe {
		t.Fatalf("BASHY_MEET_READONLY=1 1:1 DM authority = (ReadOnly=%v, AllowUnsafe=%v), want (true, false)", roDM.ReadOnly, roDM.AllowUnsafe)
	}
}
