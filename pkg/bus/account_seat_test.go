package bus

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pairAccountSeat(t *testing.T) {
	t.Helper()
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/profile" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"id":"p-owner","cards":{"public":{"display_name":"Room Owner"}}}`)
	}))
	t.Cleanup(hub.Close)
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	dir := filepath.Join(config, "outpost")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(fmt.Sprintf(`{"cloudbox":{"host":"primary","portal_url":%q,"token":"fixture"}}`, hub.URL)), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestAccountSeatAvoidsRelay(t *testing.T) {
	isolate(t)
	pairAccountSeat(t)
	sent, resolves := wireRemote(t, nil)
	if IsRemoteAddress("writer@p-owner") {
		t.Error("owner seat classified as relay")
	}
	_, err := Send(SendRequest{From: "reader", To: "writer@p-owner", Body: "hello"})
	if err == nil || !strings.Contains(err.Error(), "bashy chat send") || *resolves != 0 || len(*sent) != 0 {
		t.Errorf("send without room transport = %v, relay lookups = %d", err, *resolves)
	}
}
