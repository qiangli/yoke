//go:build !windows

package webconsole

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

func TestTeamVisible(t *testing.T) {
	h, _, cookie, _ := setupTeamTestEnv(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	isolateNeedsStore(t)
	log := filepath.Join(t.TempDir(), "tail")
	if err := os.WriteFile(log, []byte("Checking red flowers"), 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-11 * time.Minute)
	if err := os.Chtimes(log, old, old); err != nil {
		t.Fatal(err)
	}
	c := room.Card{ID: "oneshot-demo", Member: "yara-tm", Mode: "oneshot", Task: "Check flowers", Sprint: 27, PID: os.Getpid(), Joined: old.Format(time.RFC3339), LogPath: log, LaunchedBy: "Moss"}
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	defer room.Leave(c.ID)
	live, _ := room.PeekMember(c.ID)
	key := team.WindowKey(live)
	srv := httptest.NewServer(h)
	defer srv.Close()
	get := func(path string, owner bool) string {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		if owner {
			req.AddCookie(cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return string(data)
	}
	body := get("/api/team", true)
	for _, want := range []string{`"state":"quiet"`, `"starter":"Moss"`, `"working":true`, `"one_shot":true`, key, `"reports_to":"conductor:27"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("%s missing in %s", want, body)
		}
	}
	path := "/api/team?preview=" + key
	if strings.Contains(body, "red flowers") || strings.Contains(get(path, false), "red flowers") || !strings.Contains(get(path, true), "red flowers") {
		t.Fatal("preview access")
	}
	// The chat opens the newest work, so the one to ask is that work's boss,
	// not the boss of the more urgent work that gives the status.
	next := c
	next.ID, next.Sprint, next.LogPath, next.Joined = "oneshot-next", 28, "", time.Now().Format(time.RFC3339)
	if err := room.Join(next); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Members []teamMemberView `json:"members"`
	}
	if err := json.Unmarshal([]byte(get("/api/team", true)), &got); err != nil {
		t.Fatal(err)
	}
	for _, m := range got.Members {
		if m.Name == "yara-tm" && (m.State != "quiet" || m.ReportsTo != "conductor:28" || m.Window == key) {
			t.Errorf("two background jobs: %+v", m)
		}
	}
	room.Leave(next.ID)
	// A one-shot member's log is JSON event lines, not a terminal: text in it
	// that looks like a question (here "Continue? (y/n)") must never turn
	// into "waits for you" — only working or quiet apply. Because yara-tm is on
	// sprint 27 and nobody above runs, Needs you shows ONE aggregate entry
	// rather than an individual quiet or wait card.
	for _, screen := range []string{"Checking red flowers", "Continue? (y/n)"} {
		if err := os.WriteFile(log, []byte(screen), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(log, old, old); err != nil {
			t.Fatal(err)
		}
		if teamBody := get("/api/team", true); !strings.Contains(teamBody, `"state":"quiet"`) {
			t.Fatalf("one-shot log %q must stay quiet on /api/team: %s", screen, teamBody)
		}
		if needs := get("/api/sprint/needs", true); !strings.Contains(needs, `"wait-unwatched"`) || strings.Contains(needs, "waits for your answer") || strings.Contains(needs, "quiet since") || !strings.Contains(needs, `"count":1`) {
			t.Fatal(needs)
		}
		if needs := get("/api/sprint/needs", false); strings.Contains(needs, `"wait-unwatched"`) || strings.Contains(needs, `"count":1`) {
			t.Fatal("guest got wait")
		}
	}
	if err := os.WriteFile(log, []byte("resumed"), 0600); err != nil {
		t.Fatal(err)
	}
	if needs := get("/api/sprint/needs", true); !strings.Contains(needs, `"count":0`) {
		t.Fatal(needs)
	}

	t.Setenv("BASHY_AGENT", "yara-tm")
	raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Plant today?", Options: []ask.ApprovalOption{{ID: "yes"}, {ID: "no"}}})
	if body := get("/api/team", true); !strings.Contains(body, `"state":"waiting_owner"`) {
		t.Fatal(body)
	}
	if needs := get("/api/sprint/needs", true); !strings.Contains(needs, `"count":1`) || !strings.Contains(needs, "Plant today?") {
		t.Fatal(needs)
	}
}
