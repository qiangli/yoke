package webconsole

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/userprefs"
)

func TestPairedPhoneOfAnotherPersonReceivesNoPrefs(t *testing.T) {
	for _, k := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_PRINCIPAL", "BASHY_GATEWAY_CAP", "BASHY_GATEWAY_CALLER"} {
		t.Setenv(k, "")
	}
	prevDetect := principal.DetectAgentTool
	principal.DetectAgentTool = func() (string, bool) { return "", false }
	t.Cleanup(func() { principal.DetectAgentTool = prevDetect })

	isolateNeedsStore(t)
	t.Setenv(userprefs.DirEnv, filepath.Join(t.TempDir(), "prefs"))
	t.Setenv("TZ", "UTC")
	owner, err := userprefs.HostPerson()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := userprefs.Set(userprefs.SetOptions{Name: "owner_reports", Value: "as a table", CallerHuman: owner}); err != nil {
		t.Fatal(err)
	}
	if _, err := userprefs.Set(userprefs.SetOptions{Name: userprefs.KeyLanguage, Value: "fr-FR", CallerHuman: owner}); err != nil {
		t.Fatal(err)
	}

	h, s, _ := newTodayChatTestServer(t)
	if s.pairing == nil {
		s.pairing = newPairStore(filepath.Join(t.TempDir(), "pair.json"))
	}

	// Pair a phone belonging to another person ("guest") with meet + today chat scopes.
	if err := s.pairing.mutate(func(st *pairState) error {
		now := time.Now()
		if st.Grant == nil {
			st.Grant = &grant{ID: "g1", Issued: now, Expires: now.Add(time.Hour)}
		}
		st.Devices = append(st.Devices, device{
			ID:        "guest-phone",
			Grant:     st.Grant.ID,
			Scope:     []string{"meet", "today", "today.chat.read", "today.chat.write"},
			Principal: "guest",
			Issued:    now,
			Expires:   now.Add(time.Hour),
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tok, err := s.sessions.Mint(deviceSubject(currentOSUser(), "guest-phone"))
	if err != nil {
		t.Fatal(err)
	}
	guestCookie := &http.Cookie{Name: sessionCookie, Value: tok}

	// Verify /meet/api/dms/steward/messages invoked for guest-phone emits neither values nor names.
	oldRoles := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "steward", Topic: "steward.host", Holder: "codex"}}
	}
	t.Cleanup(func() { bus.HostRoles = oldRoles })
	invoked := make(chan string, 1)
	oldSet := meet.RelayDMInvokeForTest(func(_ context.Context, opt chat.Options, _ chat.Runner) (chat.Result, error) {
		invoked <- opt.Instruction
		return chat.Result{Output: "ok"}, nil
	})
	t.Cleanup(oldSet)

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/meet/api/dms/steward/messages", strings.NewReader(`{"text":"hello from guest phone"}`))
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(guestCookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("guest phone meet dm post = %d body=%s", w.Code, w.Body.String())
	}
	prompt := <-invoked
	for _, forbidden := range []string{userprefs.StartMarker, "owner_reports", "as a table", "fr-FR", "time_zone=UTC"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("paired phone of another person leaked %q:\n%s", forbidden, prompt)
		}
	}

	// Verify /api/today/chat/messages for the guest phone also emits neither values nor names.
	oldSeats := role.SprintSeats
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) { return nil, nil }
	t.Cleanup(func() { role.SprintSeats = oldSeats })
	liveChatFixture(t, "fake-assistant")
	t.Setenv("BASHY_PRINCIPAL", "")
	todayReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/today/chat/messages", strings.NewReader(`{"seat":"assistant","text":"hello assistant"}`))
	todayReq.RemoteAddr = "127.0.0.1:5555"
	todayReq.Header.Set("Origin", "http://127.0.0.1:8080")
	todayReq.Header.Set("Content-Type", "application/json")
	todayReq.AddCookie(guestCookie)
	tw := httptest.NewRecorder()
	h.ServeHTTP(tw, todayReq)
	if tw.Code != http.StatusAccepted {
		t.Fatalf("guest phone today chat post = %d body=%s", tw.Code, tw.Body.String())
	}
	posts, _, _, err := bus.Unseen("chat-steer-fixture", 10)
	if err != nil || len(posts) != 1 {
		t.Fatalf("Unseen = %v, %v", posts, err)
	}
	for _, forbidden := range []string{userprefs.StartMarker, "owner_reports", "as a table", "fr-FR", "time_zone=UTC"} {
		if strings.Contains(posts[0].Body, forbidden) {
			t.Fatalf("guest phone today chat leaked %q:\n%s", forbidden, posts[0].Body)
		}
	}
}
