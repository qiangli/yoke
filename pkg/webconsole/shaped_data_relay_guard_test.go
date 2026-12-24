package webconsole

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qiangli/yoke/pkg/hostguard"
)

// guards startDataRelay's listener: the same wrap it puts in front of the
// owner-credential-injecting relay handler.
func TestDataRelayGuard(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	g := hostguard.Wrap(hostguard.Options{}, inner)
	call := func(method, host, origin string) int {
		r := httptest.NewRequest(method, "http://127.0.0.1:0/", nil)
		r.Host = host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w.Code
	}
	if got := call(http.MethodGet, "127.0.0.1:12345", ""); got != http.StatusOK {
		t.Errorf("own-name no-origin = %d, want 200", got)
	}
	if got := call(http.MethodGet, "evil.example:12345", ""); got != http.StatusForbidden {
		t.Errorf("foreign host = %d, want 403", got)
	}
	if got := call(http.MethodPost, "127.0.0.1:12345", "https://evil.example"); got != http.StatusForbidden {
		t.Errorf("foreign origin = %d, want 403", got)
	}
}
