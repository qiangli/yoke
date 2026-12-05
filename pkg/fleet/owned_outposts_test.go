package fleet

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOwnedOutpostCache(t *testing.T) {
	for _, tc := range []struct {
		name          string
		prime         bool
		expire        bool
		switchAccount bool
		fail          bool
	}{
		{name: "ListPeers failure", fail: true},
		{name: "expired list and failed refresh", prime: true, expire: true, fail: true},
		{name: "account change", prime: true, switchAccount: true},
		{name: "revoked peer after TTL", prime: true, expire: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", config)
			path := filepath.Join(config, "outpost", "agent.json")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			requests := make(chan string, 3)
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/peers" {
					http.NotFound(w, r)
					return
				}
				token := r.Header.Get("Authorization")
				requests <- token
				if tc.prime && len(requests) == 1 && token == "Bearer first" {
					fmt.Fprint(w, `{"peers":[{"host":"OwnedHost","owned":true}]}`)
					return
				}
				if tc.fail {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				fmt.Fprint(w, `{"peers":[{"host":"OwnedHost","shared":true}]}`)
			}))
			t.Cleanup(hub.Close)
			pair := func(token string) {
				t.Helper()
				record := fmt.Sprintf(`{"cloudbox":{"host":"here","portal_url":%q,"token":%q}}`, hub.URL, token)
				if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			pair("first")
			if tc.prime {
				if host, err := OwnedOutpost("ownedhost"); host != "OwnedHost" || err != nil {
					t.Fatalf("initial lookup = %q, %v", host, err)
				}
				if host, err := OwnedOutpost("ownedhost"); host != "OwnedHost" || err != nil || len(requests) != 1 {
					t.Fatalf("fresh lookup = %q, %v, requests=%d", host, err, len(requests))
				}
			}
			if tc.expire {
				ownedOutposts.Lock()
				ownedOutposts.until = time.Now().Add(-time.Second)
				ownedOutposts.Unlock()
			}
			if tc.switchAccount {
				pair("second")
			}
			if host, err := OwnedOutpost("ownedhost"); host != "" || (err != nil) != tc.fail {
				t.Fatalf("lookup = %q, %v, expected error=%t", host, err, tc.fail)
			}
			wantCalls := 1
			if tc.prime {
				wantCalls++
			}
			if got := len(requests); got != wantCalls {
				t.Fatalf("requests = %d, want %d", got, wantCalls)
			}
			if tc.switchAccount {
				<-requests
				if got := <-requests; got != "Bearer second" {
					t.Errorf("refreshed with %q", got)
				}
			}
		})
	}
}
