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
}
