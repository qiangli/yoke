//go:build !windows

package meet

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
)

// A-272: Not running -> started read-only copy gets display name, agent id,
// role, current sprint or story, and "You are a fresh session of NAME; say so if you do not know something."
func TestGroupFreshCopyKnowsIdentity(t *testing.T) {
	shortHome, binDir, _ := setupGroupTrustStandIns(t)
	seatEverything(t)
	setupGroupRealCards(t, nil)

	cat := fleet.New()
	if err := cat.SaveAgent(fleet.Agent{
		Name:  fixtureToA,
		Nick:  "Rilke",
		Tool:  "claude",
		Model: "sonnet5",
		Role:  &fleet.AgentRole{Scope: "manager"},
	}); err != nil {
		t.Fatal(err)
	}
	settings := `{"bindings":["` + fixtureToA + `","` + fixtureToB + `","` + fixtureCc + `"]}`
	if err := os.WriteFile(shortHome+"/fleet/pool/settings.json", []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	state := `{"sessions":[{"id":"sess-copy-1","agent":{"name":"` + fixtureToA + `","nick":"Rilke","tool":"claude","model":"sonnet5"},"state":"leased","lease":"tok","holder":"lead","request":{"role":"manager","sprint":1006,"task_todo":"5f06f3dac43e","task":"secret freeform task title"}}]}`
	if err := os.WriteFile(shortHome+"/fleet/pool/state.json", []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	oldSeats := role.SprintSeats
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{
			Number: 1006,
			Open:   true,
			Holder: fixtureToA,
			Title:  "Install pages as an app",
		}}, nil
	}
	t.Cleanup(func() { role.SprintSeats = oldSeats })

	// Private 1:1 DM must still never leak into the started copy.
	dm, err := dmRoomFor(fixtureToA, fixtureHuman)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record(dm, "human", fixtureHuman, "human", "private codeword sapphire"); err != nil {
		t.Fatal(err)
	}

	capDir := t.TempDir()
	claudeBin := writeOneShotStandIn(t, binDir, "claude", capDir, `printf '{"type":"assistant","message":{"content":[{"type":"text","text":"fresh copy stand-in answer"}]},"session_id":"s-copy"}\n'`)
	t.Setenv(fleet.ToolBinaryOverrideEnv("claude"), claudeBin)
	oldRunner := apiRunner
	apiRunner = func() chat.Runner { return nil }
	t.Cleanup(func() { apiRunner = oldRunner })

	srv := serveTest(t)
	st := createChatRoomForTest(t, srv, "Copy identity", []string{fixtureToA}, []string{fixtureCc})
	resp, raw := doJSON(t, srv, "POST", "/api/rooms/"+st.ID+"/post", map[string]string{"text": "who are you?"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post: %d (%s)", resp.StatusCode, raw)
	}
	awaitAnswers(t, &st)

	argv, _, count := readOneShotCapture(t, capDir)
	if count != 1 || len(argv) == 0 {
		t.Fatalf("expected 1 stand-in copy launch, got count=%d argv=%q", count, argv)
	}
	prompt := argv[len(argv)-1]
	if !strings.Contains(strings.Join(argv, " "), "--permission-mode plan") {
		t.Errorf("copy must remain read-only: argv=%q", argv)
	}
	if strings.Contains(prompt, "sapphire") {
		t.Errorf("copy prompt leaked 1:1 chat memory:\n%s", prompt)
	}
	for _, forbidden := range []string{"Install pages as an app", "secret freeform task title"} {
		if strings.Contains(prompt, forbidden) {
			t.Errorf("copy prompt leaked free-form title/task %q:\n%s", forbidden, prompt)
		}
	}
	for _, want := range []string{
		"Rilke",
		fixtureToA,
		"manager",
		"sprint 1006",
		"story 5f06f3dac43e",
		"You are a fresh session of Rilke; say so if you do not know something.",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("copy instruction missing %q:\n%s", want, prompt)
		}
	}
}
