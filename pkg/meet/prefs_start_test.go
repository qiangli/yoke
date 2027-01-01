package meet

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/userprefs"
)

func seedOwnerPrefsForMeet(t *testing.T) string {
	t.Helper()
	for _, k := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_PRINCIPAL", "BASHY_GATEWAY_CAP", "BASHY_GATEWAY_CALLER"} {
		t.Setenv(k, "")
	}
	prevDetect := principal.DetectAgentTool
	principal.DetectAgentTool = func() (string, bool) { return "", false }
	t.Cleanup(func() { principal.DetectAgentTool = prevDetect })

	t.Setenv(userprefs.DirEnv, filepath.Join(t.TempDir(), "prefs"))
	t.Setenv("TZ", "UTC")
	owner, err := userprefs.HostPerson()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("USER", owner)
	if _, err := userprefs.Set(userprefs.SetOptions{Name: "owner_reports", Value: "as a table", CallerHuman: owner}); err != nil {
		t.Fatal(err)
	}
	if _, err := userprefs.Set(userprefs.SetOptions{Name: userprefs.KeyLanguage, Value: "fr-FR", CallerHuman: owner}); err != nil {
		t.Fatal(err)
	}
	return owner
}

func assertNoPrefsLeaked(t *testing.T, label, text string) {
	t.Helper()
	for _, forbidden := range []string{userprefs.StartMarker, "owner_reports", "as a table", "fr-FR", "time_zone=UTC", "22:00-07:00", "09:00-17:00"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("%s leaked preference %q:\n%s", label, forbidden, text)
		}
	}
}

func TestAssistantPromptIncludesUserPrefs(t *testing.T) {
	todayFixture(t)
	owner := seedOwnerPrefsForMeet(t)
	dm, err := ensureRelayDM("assistant", owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := appendRelayDMRoomEvent(dm.room, dm.Agent, relayDMEvent{
		request: "req-1",
		Speaker: owner,
		Role:    "user",
		Text:    "hello",
		Status:  "ok",
		TS:      nowFn(),
	}); err != nil {
		t.Fatal(err)
	}
	prompt, err := dm.promptAt("req-1", "hello")()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{userprefs.StartMarker, "language=fr-FR (asked)", "time_zone=UTC (assumed)", "owner_reports"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("assistant prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestRoleAndRelayPromptsHidePrefsFromGuests(t *testing.T) {
	todayFixture(t)
	seedOwnerPrefsForMeet(t)

	// 1. Direct relay/role DM opened for a guest: neither promptAt nor prepareTurn leaks prefs.
	for _, roleName := range []string{"assistant", "steward", "codex"} {
		dm, err := ensureRelayDM(roleName, "guest")
		if err != nil {
			t.Fatal(err)
		}
		if dm.memory != nil {
			if err := appendRelayDMRoomEvent(dm.room, dm.Agent, relayDMEvent{
				request: "req-guest",
				Speaker: "guest",
				Role:    "user",
				Text:    "hello",
				Status:  "ok",
				TS:      nowFn(),
			}); err != nil {
				t.Fatal(err)
			}
			prompt, err := dm.promptAt("req-guest", "hello")()
			if err != nil {
				t.Fatal(err)
			}
			assertNoPrefsLeaked(t, "relayDM.promptAt("+roleName+", guest)", prompt)
		}
	}

	// 2. Role DM inbox briefing (briefRoleDMInbox) for a guest role room leaks no prefs.
	oldRoles := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "steward", Topic: "steward.host", Holder: "codex"}}
	}
	t.Cleanup(func() { bus.HostRoles = oldRoles })
	guestRoom, _, err := openRoleDM("steward", "guest")
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendEvent(guestRoom.ID, Event{Kind: "human", Speaker: "guest", To: "steward", Text: "help me", TS: nowFn()}); err != nil {
		t.Fatal(err)
	}
	directed, _, _, _, err := UnreadRecords(guestRoom.ID, "codex", 0)
	if err != nil || len(directed) == 0 {
		t.Fatalf("UnreadRecords = %+v, %v", directed, err)
	}
	for _, rec := range directed {
		assertNoPrefsLeaked(t, "briefRoleDMInbox(guest)", rec.Event.Text)
	}

	// 3. HTTP role chat when mounted with Actor returning a guest leaks no prefs.
	invoked := make(chan chat.Options, 1)
	oldInvoke := invokeRelayDM
	invokeRelayDM = func(_ context.Context, opt chat.Options, _ chat.Runner) (chat.Result, error) {
		invoked <- opt
		return chat.Result{Output: "hi guest"}, nil
	}
	t.Cleanup(func() { invokeRelayDM = oldInvoke })

	h := HandlerWith(t.Context(), MountOptions{
		Gate:  func(next http.Handler) http.Handler { return next },
		Actor: func(*http.Request) string { return "guest" },
	})
	w := meetAPIRequest(t, h, http.MethodPost, "/api/dms/steward/messages", `{"text":"hello steward"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("guest steward post = %d body=%s", w.Code, w.Body.String())
	}
	opt := <-invoked
	assertNoPrefsLeaked(t, "HTTP guest role chat", opt.Instruction)
}

func TestRelayDMRequestOwnerRuleForPrefs(t *testing.T) {
	todayFixture(t)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	pinFleet(t)
	owner := seedOwnerPrefsForMeet(t)

	oldRoles := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "steward", Topic: "steward.host", Holder: "codex"}}
	}
	t.Cleanup(func() { bus.HostRoles = oldRoles })

	invoked := make(chan chat.Options, 8)
	oldInvoke := invokeRelayDM
	invokeRelayDM = func(_ context.Context, opt chat.Options, _ chat.Runner) (chat.Result, error) {
		invoked <- opt
		return chat.Result{Output: "ok"}, nil
	}
	t.Cleanup(func() { invokeRelayDM = oldInvoke })

	oldContained, oldStart := trustedBashyWorkContainment, startRelayDMWork
	trustedBashyWorkContainment = func() (bool, string) { return true, "trusted test runner" }
	workCalls := make(chan chat.SessionOptions, 8)
	startRelayDMWork = func(_ context.Context, agent string, opts chat.SessionOptions) (*chat.Session, error) {
		workCalls <- opts
		return &chat.Session{Agent: agent}, nil
	}
	t.Cleanup(func() { trustedBashyWorkContainment, startRelayDMWork = oldContained, oldStart })

	const ssoSecret = "meet-prefs-owner-rule-secret"
	t.Setenv("BASHY_MEET_SSO_SECRET", ssoSecret)
	standalone := Handler(t.Context())

	signVouched := func(method, path, body, user, rel string) *http.Request {
		r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		prefix := "/h/demo/meet"
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		r.Header.Set(coopauth.HdrForwardedPrefix, prefix)
		r.Header.Set(coopauth.HdrRemoteUser, user)
		r.Header.Set(coopauth.HdrRemoteEmail, user)
		r.Header.Set(coopauth.HdrIdentityTs, ts)
		mac := hmac.New(sha256.New, []byte(ssoSecret))
		mac.Write([]byte(user + "\n\n" + prefix + "\n" + ts))
		r.Header.Set(coopauth.HdrIdentitySig, hex.EncodeToString(mac.Sum(nil)))
		if rel != "" {
			r.Header.Set(coopauth.HdrRelationship, rel)
			mac = hmac.New(sha256.New, []byte(ssoSecret))
			mac.Write([]byte("v2\n" + rel + "\n\n\n\n" + user + "\n" + prefix + "\n" + ts))
			r.Header.Set(coopauth.HdrRelationshipSig, hex.EncodeToString(mac.Sum(nil)))
		}
		return r
	}

	assertHasOwnerPrefs := func(label, text string) {
		t.Helper()
		for _, want := range []string{userprefs.StartMarker, "language=fr-FR (asked)", "owner_reports"} {
			if !strings.Contains(text, want) {
				t.Fatalf("%s missing owner preference %q:\n%s", label, want, text)
			}
		}
	}

	// 1. Vouched visitor without a user name: empty Remote-User is refused (403)
	// and never reaches the agent; a whitespace-only Remote-User (vouched with no
	// real name) or a vouched request whose embedded Actor returns "" never sends
	// preferences to the agent (neither promptAt, prepareTurn, nor SkipUserPrefs).
	for _, path := range []string{"/api/dms/steward/messages", "/api/dms/codex/work"} {
		w := httptest.NewRecorder()
		standalone.ServeHTTP(w, signVouched(http.MethodPost, path, `{"text":"hello"}`, "", coopauth.RelMember))
		if w.Code != http.StatusForbidden {
			t.Fatalf("empty vouched user %s = %d, want 403 body=%s", path, w.Code, w.Body.String())
		}
	}
	select {
	case opt := <-invoked:
		t.Fatalf("empty vouched user invoked agent: %+v", opt)
	case opts := <-workCalls:
		t.Fatalf("empty vouched user started work: %+v", opts)
	default:
	}

	// Vouched whitespace-only Remote-User (coopauth admits as "user", work refuses
	// blank id.User with 403), non-alnum Remote-User ("@", admits as "user"), and
	// embedded mount where Actor returns "" while vouched: no prefs leak.
	for _, tc := range []struct {
		name     string
		h        http.Handler
		user     string
		wantWork int
	}{
		{"standalone-blank-username", standalone, "   ", http.StatusForbidden},
		{"standalone-non-alnum-username", standalone, "@", http.StatusAccepted},
		{"mounted-empty-actor", HandlerWith(t.Context(), MountOptions{
			Gate:  func(next http.Handler) http.Handler { return gate(serveGuard(), next.ServeHTTP) },
			Actor: func(*http.Request) string { return "" },
		}), "@", http.StatusAccepted},
	} {
		w := httptest.NewRecorder()
		tc.h.ServeHTTP(w, signVouched(http.MethodPost, "/api/dms/steward/messages", `{"text":"hi"}`, tc.user, coopauth.RelMember))
		if w.Code != http.StatusAccepted {
			t.Fatalf("%s steward messages = %d body=%s", tc.name, w.Code, w.Body.String())
		}
		assertNoPrefsLeaked(t, tc.name+" steward messages", (<-invoked).Instruction)

		w = httptest.NewRecorder()
		tc.h.ServeHTTP(w, signVouched(http.MethodPost, "/api/dms/codex/work", `{"text":"work"}`, tc.user, coopauth.RelMember))
		if w.Code != tc.wantWork {
			t.Fatalf("%s codex work = %d, want %d body=%s", tc.name, w.Code, tc.wantWork, w.Body.String())
		}
		if tc.wantWork == http.StatusAccepted {
			workOpt := <-workCalls
			if !workOpt.SkipUserPrefs {
				t.Fatalf("%s codex work SkipUserPrefs = false, want true", tc.name)
			}
			assertNoPrefsLeaked(t, tc.name+" codex work", workOpt.Prompt)
		}
	}

	// 2. Vouched visitor with the owner's login name (RelMember / RelAccount):
	// no preferences text reaches the agent in messages or work.
	for _, rel := range []string{coopauth.RelMember, coopauth.RelAccount} {
		w := httptest.NewRecorder()
		standalone.ServeHTTP(w, signVouched(http.MethodPost, "/api/dms/steward/messages", `{"text":"hi"}`, owner, rel))
		if w.Code != http.StatusAccepted {
			t.Fatalf("same-name %s steward messages = %d body=%s", rel, w.Code, w.Body.String())
		}
		assertNoPrefsLeaked(t, "same-name "+rel+" steward messages", (<-invoked).Instruction)

		w = httptest.NewRecorder()
		standalone.ServeHTTP(w, signVouched(http.MethodPost, "/api/dms/steward/work", `{"text":"work"}`, owner, rel))
		if w.Code != http.StatusAccepted {
			t.Fatalf("same-name %s steward work = %d body=%s", rel, w.Code, w.Body.String())
		}
		workOpt := <-workCalls
		if !workOpt.SkipUserPrefs {
			t.Fatalf("same-name %s steward work SkipUserPrefs = false, want true", rel)
		}
		assertNoPrefsLeaked(t, "same-name "+rel+" steward work", workOpt.Prompt)

		w = httptest.NewRecorder()
		standalone.ServeHTTP(w, signVouched(http.MethodPost, "/api/dms/codex/work", `{"text":"work"}`, owner, rel))
		if w.Code != http.StatusAccepted {
			t.Fatalf("same-name %s codex work = %d body=%s", rel, w.Code, w.Body.String())
		}
		if workOpt := <-workCalls; !workOpt.SkipUserPrefs {
			t.Fatalf("same-name %s codex work SkipUserPrefs = false, want true", rel)
		}
	}

	// 3. Owner at the computer itself (direct loopback) still gets preferences.
	localW := meetAPIRequest(t, standalone, http.MethodPost, "/api/dms/steward/messages", `{"text":"local hello"}`)
	if localW.Code != http.StatusAccepted {
		t.Fatalf("local owner steward messages = %d body=%s", localW.Code, localW.Body.String())
	}
	assertHasOwnerPrefs("local owner steward messages", (<-invoked).Instruction)

	localWorkW := meetAPIRequest(t, standalone, http.MethodPost, "/api/dms/steward/work", `{"text":"local work"}`)
	if localWorkW.Code != http.StatusAccepted {
		t.Fatalf("local owner steward work = %d body=%s", localWorkW.Code, localWorkW.Body.String())
	}
	localWorkOpt := <-workCalls
	if localWorkOpt.SkipUserPrefs {
		t.Fatalf("local owner steward work SkipUserPrefs = true, want false")
	}
	assertHasOwnerPrefs("local owner steward work", localWorkOpt.Prompt)

	localCodexW := meetAPIRequest(t, standalone, http.MethodPost, "/api/dms/codex/work", `{"text":"local codex work"}`)
	if localCodexW.Code != http.StatusAccepted {
		t.Fatalf("local owner codex work = %d body=%s", localCodexW.Code, localCodexW.Body.String())
	}
	if localCodexOpt := <-workCalls; localCodexOpt.SkipUserPrefs {
		t.Fatalf("local owner codex work SkipUserPrefs = true, want false")
	}

	// Colliding DM slug after owner opened the room still denies prefs to visitor.
	collideW := httptest.NewRecorder()
	standalone.ServeHTTP(collideW, signVouched(http.MethodPost, "/api/dms/codex/work", `{"text":"collide"}`, owner+"_", coopauth.RelMember))
	if collideW.Code != http.StatusAccepted {
		t.Fatalf("colliding visitor codex work = %d body=%s", collideW.Code, collideW.Body.String())
	}
	if collideOpt := <-workCalls; !collideOpt.SkipUserPrefs {
		t.Fatalf("colliding visitor codex work SkipUserPrefs = false, want true")
	}

	// 4. Owner through a prefixed page (RelOwner) still gets preferences.
	prefixedW := httptest.NewRecorder()
	standalone.ServeHTTP(prefixedW, signVouched(http.MethodPost, "/api/dms/steward/messages", `{"text":"prefixed hello"}`, "owner@example.com", coopauth.RelOwner))
	if prefixedW.Code != http.StatusAccepted {
		t.Fatalf("prefixed owner steward messages = %d body=%s", prefixedW.Code, prefixedW.Body.String())
	}
	assertHasOwnerPrefs("prefixed owner steward messages", (<-invoked).Instruction)

	prefixedWorkW := httptest.NewRecorder()
	standalone.ServeHTTP(prefixedWorkW, signVouched(http.MethodPost, "/api/dms/steward/work", `{"text":"prefixed work"}`, "owner@example.com", coopauth.RelOwner))
	if prefixedWorkW.Code != http.StatusAccepted {
		t.Fatalf("prefixed owner steward work = %d body=%s", prefixedWorkW.Code, prefixedWorkW.Body.String())
	}
	prefixedWorkOpt := <-workCalls
	if prefixedWorkOpt.SkipUserPrefs {
		t.Fatalf("prefixed owner steward work SkipUserPrefs = true, want false")
	}
	assertHasOwnerPrefs("prefixed owner steward work", prefixedWorkOpt.Prompt)
}
