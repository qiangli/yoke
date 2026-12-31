//go:build !windows

package webconsole

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

// TestTodayWaitNamesMemberOrSession verifies that wait lines (Needs you and
// desktop notices) name the team member, never only "claude", and that for
// sessions the owner opened without a member name each line shows its session
// name (e.g. claude-fe3dfc72), distinguishing two such sessions.
func TestTodayWaitNamesMemberOrSession(t *testing.T) {
	isolateNeedsStore(t)
	h, s, cookie := newTodayChatTestServer(t)
	oldStill, oldAsst, oldStew := waitStillFor, currentAssistant, currentSteward
	waitStillFor = 0
	currentAssistant = func() (string, string) { return "", "" }
	currentSteward = func() string { return "" }
	t.Cleanup(func() {
		waitStillFor, currentAssistant, currentSteward = oldStill, oldAsst, oldStew
	})

	cat := fleet.New()
	if err := cat.SaveAgent(fleet.Agent{Name: "member-wren", Nick: "Wren", Tool: "claude", Model: "m1"}); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	permPrompt := "Do you want to run this command?\n❯ 1. Allow once\n  2. Always allow\n  3. No\n"
	signInPrompt := "Enter your API key: "

	join := func(card room.Card, screen string) {
		t.Helper()
		p := filepath.Join(dir, card.ID+".screen")
		if err := os.WriteFile(p, []byte(screen), 0o600); err != nil {
			t.Fatal(err)
		}
		card.Mode = "interactive"
		card.PID = os.Getpid()
		card.CtlSock = filepath.Join(dir, card.ID+".ctl")
		card.LogPath = p
		card.Cols = 80
		card.Rows = 24
		card.Caps = []string{room.CapKeyboardControl}
		if err := room.Join(card); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { room.Leave(card.ID) })
	}

	// 1. Two sessions opened by the owner without a member name (typical claude-<8hex> IDs).
	join(room.Card{ID: "claude-fe3dfc72", Nick: "claude-fe3dfc72", Tool: "claude"}, permPrompt)
	join(room.Card{ID: "claude-91a2b3c4", Tool: "claude"}, signInPrompt)

	// 2. A member session whose card has Member set and Tool="claude" (no card Nick).
	join(room.Card{ID: "claude-00112233", Tool: "claude", Member: "member-wren"}, permPrompt)

	// 3. A member session whose member is not in the catalog (or has no Nick).
	join(room.Card{ID: "claude-44556677", Tool: "claude", Member: "uncataloged-mira"}, permPrompt)

	srv := httptest.NewServer(h)
	defer srv.Close()
	s.boards.mu.Lock()
	s.boards.board, s.boards.at = fakeBoard(t), time.Now()
	s.boards.mu.Unlock()

	req, _ := http.NewRequest("GET", srv.URL+"/api/sprint", nil)
	req.AddCookie(cookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	boardBytes, _ := io.ReadAll(res.Body)
	board := string(boardBytes)

	for _, want := range []string{
		"claude-fe3dfc72 waits for your answer",
		"claude-91a2b3c4 needs a sign-in",
		"Wren waits for your answer",
		"uncataloged-mira waits for your answer",
		`"wait_agent":"claude-fe3dfc72"`,
		`"wait_agent":"claude-91a2b3c4"`,
		`"wait_agent":"Wren"`,
		`"wait_agent":"uncataloged-mira"`,
	} {
		if !strings.Contains(board, want) {
			t.Errorf("board missing %q\nfull board: %s", want, board)
		}
	}
	for _, forbid := range []string{
		`"claude waits for your answer"`,
		`"claude needs a sign-in"`,
		`"wait_agent":"claude"`,
	} {
		if strings.Contains(board, forbid) {
			t.Errorf("board must never name bare claude (%s)\nfull board: %s", forbid, board)
		}
	}

	qs := s.openQuestions(time.Now())
	if len(qs) != 4 {
		t.Fatalf("openQuestions count = %d, want 4: %+v", len(qs), qs)
	}
	seenAgents := map[string]bool{}
	for _, q := range qs {
		if strings.EqualFold(q.agent, "claude") {
			t.Errorf("desktop notice agent must never be bare claude: %+v", q)
		}
		seenAgents[q.agent] = true
	}
	for _, want := range []string{"claude-fe3dfc72", "claude-91a2b3c4", "Wren", "uncataloged-mira"} {
		if !seenAgents[want] {
			t.Errorf("desktop notices missing %q; got %+v", want, qs)
		}
	}
}
