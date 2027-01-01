package meet

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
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
