package fleet

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type fakeUpgradeMaster struct {
	mu   sync.Mutex
	puts []string
}

func (f *fakeUpgradeMaster) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Authorization") != "Bearer owner-token" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/satellites":
		_ = json.NewEncoder(w).Encode(map[string]any{"satellites": []map[string]any{{"id": "sat-1", "name": "zoo", "state": "enabled"}}})
	case r.Method == http.MethodPut && r.URL.Path == "/api/v1/satellites/sat-1/upgrade-target":
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.puts = append(f.puts, strings.TrimSpace(string(b)))
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func runSatelliteUpgrade(t *testing.T, fake *fakeUpgradeMaster, args ...string) (string, error) {
	t.Helper()
	isolatedFleetRoot(t)
	srv := httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(srv.Close)
	t.Setenv("BASHY_CLOUDBOX_URL", srv.URL)
	t.Setenv("BASHY_FLEET_TOKEN", "owner-token")
	t.Setenv("BASHY_API_KEY", "")
	cmd := NewSatelliteCmd()
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&strings.Builder{})
	cmd.SetArgs(append([]string{"upgrade"}, args...))
	err := cmd.Execute()
	return out.String(), err
}

func TestSatelliteUpgradeAutoClearsPin(t *testing.T) {
	fake := &fakeUpgradeMaster{}
	out, err := runSatelliteUpgrade(t, fake, "zoo", "--auto")
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.puts) != 1 || fake.puts[0] != `{"target":""}` || !strings.Contains(out, "update_mode auto") {
		t.Fatalf("puts=%v out=%q", fake.puts, out)
	}
}

func TestSatelliteUpgradePinsRelease(t *testing.T) {
	fake := &fakeUpgradeMaster{}
	out, err := runSatelliteUpgrade(t, fake, "sat-1", "--to", "v0.18.85")
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.puts) != 1 || fake.puts[0] != `{"target":"v0.18.85"}` || !strings.Contains(out, "update_mode manual (pinned to v0.18.85)") {
		t.Fatalf("puts=%v out=%q", fake.puts, out)
	}
}

func TestSatelliteUpgradeRefusesBadArgs(t *testing.T) {
	for _, args := range [][]string{{"zoo"}, {"zoo", "--auto", "--to", "v1.0.0"}, {"zoo", "--to", "latest"}} {
		fake := &fakeUpgradeMaster{}
		if _, err := runSatelliteUpgrade(t, fake, args...); err == nil || len(fake.puts) != 0 {
			t.Fatalf("%v accepted (puts=%v)", args, fake.puts)
		}
	}
	fake := &fakeUpgradeMaster{}
	if out, err := runSatelliteUpgrade(t, fake, "zoo", "--auto", "--dry-run"); err != nil || len(fake.puts) != 0 || !strings.HasPrefix(out, "dry-run") {
		t.Fatalf("dry-run: err=%v puts=%v out=%q", err, fake.puts, out)
	}
}
