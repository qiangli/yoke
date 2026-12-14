package resources

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type circleTransport func(*http.Request) (*http.Response, error)

func (f circleTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCircleGateway(t *testing.T) {
	zero, commit := strings.Repeat("0", 40), strings.Repeat("a", 40)
	packet := func(old, new, ref string) string {
		line := old + " " + new + " refs/heads/" + ref + "\x00report-status\n"
		return fmt.Sprintf("%04x%s", 4+len(line), line)
	}
	branch := "sprint-1/test"
	create := packet(zero, commit, branch)
	git := "/cap/repo/git-receive-pack"
	for _, tc := range []struct{ path, body, dest string }{
		{"/cap/v1/responses", "{}", "https://api.openai.com/v1/responses"},
		{git, create + "0000PACK", "https://example.invalid/r/git-receive-pack"},
		{git, packet(commit, zero, branch) + "0000", ""},
		{git, packet(zero, commit, "main") + "0000", ""},
		{git, create + create + "0000", ""},
		{git, "0000", ""},
		{"/bad/v1/responses", "", ""},
		{"/cap/v1/files", "", ""},
	} {
		called := false
		g := circleGateway{capability: "cap", origin: "https://example.invalid/r", key: "key", token: "token", branch: branch, transport: circleTransport(func(r *http.Request) (*http.Response, error) {
			called = true
			b, _ := io.ReadAll(r.Body)
			if string(b) != tc.body || r.URL.String() != tc.dest || r.Header.Get("Cookie") != "" {
				t.Errorf("unexpected forwarding to %s", r.URL)
			}
			if tc.path == git {
				if _, pass, ok := r.BasicAuth(); !ok || pass != "token" {
					t.Error("git auth")
				}
			} else if r.Header.Get("Authorization") != "Bearer key" {
				t.Error("API auth")
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		})}
		req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		req.Header.Set("Cookie", "untrusted")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		if called != (tc.dest != "") || called != (w.Code == 200) {
			t.Errorf("%s returned %d", tc.path, w.Code)
		}
	}
}
