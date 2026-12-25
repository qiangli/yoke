package webconsole

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/websession"
)

// The console steers as the signed-in person only: the owner's session, from
// the console's own page, on a host the console serves.
func TestDashboardSteerIsThePerson(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	sock := filepath.Join(t.TempDir(), "control")
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := room.Join(room.Card{ID: "boss", Tool: "codex", PID: os.Getpid(), CtlSock: sock}); err != nil {
		t.Fatal(err)
	}
	sessions := websession.NewStore(time.Hour, nil)
	h := newTestHandler(t, Options{Sessions: sessions})
	mint := func(user string) string {
		t.Helper()
		v, err := sessions.Mint(user)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		name, user, host, origin string
		want                     int
	}{
		{"no session", "", "127.0.0.1:8989", "http://127.0.0.1:8989", http.StatusForbidden},
		{"another user", "guest", "127.0.0.1:8989", "http://127.0.0.1:8989", http.StatusForbidden},
		{"foreign origin", currentOSUser(), "127.0.0.1:8989", "https://outside.example", http.StatusForbidden},
		{"another local port", currentOSUser(), "127.0.0.1:8989", "http://127.0.0.1:9999", http.StatusForbidden},
		{"null origin", currentOSUser(), "127.0.0.1:8989", "null", http.StatusForbidden},
		{"rebinding host", currentOSUser(), "outside.example", "http://outside.example", http.StatusForbidden},
		{"rebinding to our name's child", currentOSUser(), "localhost.outside.example", "http://localhost.outside.example", http.StatusForbidden},
		{"the person by address", currentOSUser(), "192.0.2.7:8989", "http://192.0.2.7:8989", http.StatusOK},
		{"the person", currentOSUser(), "127.0.0.1:8989", "http://127.0.0.1:8989", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Truncate(sock, 0); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, "/api/sessions/boss/interrupt", strings.NewReader("{}"))
			r.Host, r.RemoteAddr = tc.host, "127.0.0.1:50000"
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Content-Type", "application/json")
			if tc.user != "" {
				r.AddCookie(&http.Cookie{Name: sessionCookie, Value: mint(tc.user)})
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			sent, _ := os.ReadFile(sock)
			if w.Code != tc.want || (len(sent) > 0) != (tc.want == http.StatusOK) {
				t.Fatalf("got %d, %d bytes reached the terminal: %s", w.Code, len(sent), w.Body.String())
			}
		})
	}
}
