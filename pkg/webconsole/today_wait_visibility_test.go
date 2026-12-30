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

	"github.com/qiangli/yoke/pkg/room"
)

func TestTodayWaitVisibilityAndRepeat(t *testing.T) {
	isolateNeedsStore(t)
	h, s, cookie := newTodayChatTestServer(t)
	dir := t.TempDir()
	screen := filepath.Join(dir, "screen")
	write := func(b string) {
		if err := os.WriteFile(screen, []byte(b), 0600); err != nil {
			t.Fatal(err)
		}
	}
	card := room.Card{ID: "wait-repeat", Mode: "interactive", Tool: "claude", PID: os.Getpid(), CtlSock: filepath.Join(dir, "ctl"), LogPath: screen, Cols: 80, Rows: 24, Caps: []string{room.CapKeyboardControl}}
	write("x")
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(card.ID) })

	srv := httptest.NewServer(h)
	defer srv.Close()
	do := func(method, path, body string, owner bool) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if owner {
			req.AddCookie(cookie)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", srv.URL)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	s.boards.mu.Lock()
	s.boards.board, s.boards.at = fakeBoard(t), time.Now()
	s.boards.mu.Unlock()
	for kind, text := range map[string]string{
		"choice": "Which customer first, SECRETNAME?\n❯ 1. Alpha\n  2. Beta\n",
		"yesno":  "Send it to SECRETNAME? (y/n) ",
		"free":   "What does SECRETNAME pay?\n> ",
		"signin": "Password:",
		"quiet":  "some SECRETNAME output",
	} {
		write(text)
		s.terminalWaits(time.Now().Add(-3 * time.Minute))
		for _, path := range []string{"/api/sprint", "/api/sprint/needs"} {
			_, own := do("GET", path, "", true)
			if path == "/api/sprint/needs" && !strings.Contains(own, `"count":1`) {
				t.Errorf("%s: wait not counted", kind)
			}
			if !strings.Contains(own, `"id":"wait-`) {
				t.Errorf("%s %s: owner misses it", kind, path)
			}
			code, b := do("GET", path, "", false)
			if strings.Contains(b, "SECRETNAME") || strings.Contains(b, `"wait_kind"`) || strings.Contains(b, `"id":"wait-`) || path == "/api/sprint/needs" && strings.Contains(b, `"count":1`) {
				t.Errorf("%s %s: reader without typing right sees it (%d, question text %v)", kind, path, code, strings.Contains(b, "SECRETNAME"))
			}
		}
	}
	// The same question asked again after another screen.
	q := "Continue with the next file?\n❯ 1. Skip\n  2. Keep\n"
	now := time.Now()
	write(q)
	s.terminalWaits(now)
	first := s.terminalWaits(now.Add(5 * time.Second))
	write("working on it\n")
	s.terminalWaits(now.Add(6 * time.Second))
	write(q)
	s.terminalWaits(now.Add(7 * time.Second))
	second := s.terminalWaits(now.Add(12 * time.Second))
	if len(first) != 1 || len(second) != 1 {
		t.Fatal(len(first), len(second))
	}
	if first[0].ID == second[0].ID {
		t.Error("second arrival has the ID of the first: it is never sounded")
	}
	if code, _ := do("POST", "/api/sprint/needs/"+first[0].ID, `{"verdict":"allow","option":"2"}`, true); code != http.StatusForbidden {
		t.Errorf("a click on the first question answers the second: %d", code)
	}
}
