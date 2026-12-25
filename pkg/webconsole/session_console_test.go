package webconsole

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/websession"
)

func TestDashboardSessionConsoleAndControls(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	dir := t.TempDir()
	card := room.Card{ID: "instance:example", Tool: "claude", PID: os.Getpid(), LogPath: filepath.Join(dir, "capture"), CtlSock: filepath.Join(dir, "control"), Cols: 96, Rows: 28}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(card.LogPath, "hello\r\n")
	write(card.CtlSock, "")
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	sessions := websession.NewStore(time.Hour, nil)
	h := newTestHandler(t, Options{Sessions: sessions})
	val, err := sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: sessionCookie, Value: val}
	base := "/api/sessions/" + card.ID + "/"
	for _, action := range []string{"console", "steer", "interrupt"} {
		method := http.MethodPost
		if action == "console" {
			method = http.MethodGet
		}
		if w := do(h, method, base+action, "127.0.0.1:8989", nil); w.Code != http.StatusForbidden {
			t.Fatalf("unsigned %s = %d %s", action, w.Code, w.Body.String())
		}
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	endpoint := "ws" + strings.TrimPrefix(srv.URL, "http") + base + "console"
	if ws, resp, err := websocket.DefaultDialer.Dial(endpoint, http.Header{"Cookie": {cookie.String()}, "Origin": {"http://localhost:9876"}}); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		if ws != nil {
			_ = ws.Close()
		}
		t.Fatalf("foreign origin: %v response=%v", err, resp)
	}
	ws, resp, err := websocket.DefaultDialer.Dial(endpoint, http.Header{"Cookie": {cookie.String()}, "Origin": {srv.URL}})
	if err != nil {
		t.Fatalf("attach: %v response=%v", err, resp)
	}
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	var geometry struct {
		Type       string
		Cols, Rows int
	}
	if err := ws.ReadJSON(&geometry); err != nil || geometry.Type != "geometry" || geometry.Cols != 96 || geometry.Rows != 28 {
		t.Fatalf("geometry=%+v err=%v", geometry, err)
	}
	kind, data, err := ws.ReadMessage()
	if err != nil || kind != websocket.BinaryMessage || string(data) != "hello\r\n" {
		t.Fatalf("replay=%q err=%v", data, err)
	}
	write(card.LogPath, "hello\r\nnext line\r\n")
	kind, data, err = ws.ReadMessage()
	if err != nil || kind != websocket.BinaryMessage || string(data) != "next line\r\n" {
		t.Fatalf("follow=%q err=%v", data, err)
	}
	post := func(path string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"text":"next"}`))
		r.RemoteAddr, r.Host = "127.0.0.1:8989", "localhost:8989"
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s = %d %s", path, w.Code, w.Body.String())
		}
	}
	post("/api/sessions/instance:exam/steer", http.StatusNotFound)
	post(base+"steer", http.StatusOK)
	post(base+"interrupt", http.StatusOK)
	for _, prompt := range []string{"Trust this folder? Continue only if you trust these files.", "Approve this command?"} {
		write(card.LogPath, prompt)
		post(base+"steer", http.StatusConflict)
		post(base+"interrupt", http.StatusConflict)
	}
	got, err := os.ReadFile(card.CtlSock)
	if err != nil || string(got) != agentpty.TextFrame("next")+agentpty.VerbatimFrame([]byte{0x1b}) {
		t.Fatalf("control frames=%q err=%v", got, err)
	}
}
