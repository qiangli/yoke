package webconsole

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
)

// The whole standalone server with the real Steward window in it: only a
// request made to one of this computer's names reaches a terminal.
func TestStewardWindowSteersOnlyUnderOurOwnNames(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	dir := t.TempDir()
	card := room.Card{ID: "instance:example", Tool: "claude", PID: os.Getpid(), LogPath: filepath.Join(dir, "capture"), CtlSock: filepath.Join(dir, "control"), Cols: 96, Rows: 28}
	for path, text := range map[string]string{card.LogPath: "hello\r\n", card.CtlSock: ""} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(meet.Handler(t.Context()))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	_, port, _ := strings.Cut(addr, ":")
	base := "/api/sessions/" + card.ID + "/"
	steer := func(host string) int {
		t.Helper()
		r, err := http.NewRequest("POST", srv.URL+base+"steer", strings.NewReader(`{"text":"next"}`))
		if err != nil {
			t.Fatal(err)
		}
		r.Host = host
		r.Header.Set("Origin", "http://"+host)
		r.Header.Set("Content-Type", "application/json")
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	attach := func(host string) error {
		ws, _, err := websocket.DefaultDialer.Dial("ws://"+addr+base+"console", http.Header{"Host": {host}, "Origin": {"http://" + host}})
		if err == nil {
			ws.Close()
		}
		return err
	}
	typed := func() string { b, _ := os.ReadFile(card.CtlSock); return string(b) }

	foreign := "outside.example:" + port
	if code := steer(foreign); code != http.StatusForbidden || typed() != "" {
		t.Errorf("foreign name steer: %d, typed %q", code, typed())
	}
	if attach(foreign) == nil {
		t.Error("foreign name opened the terminal view")
	}
	if code := steer("localhost:" + port); code != http.StatusOK || typed() != agentpty.TextFrame("next") {
		t.Errorf("own name steer: %d, typed %q", code, typed())
	}
	if err := attach("localhost:" + port); err != nil {
		t.Errorf("own name terminal view: %v", err)
	}
}
