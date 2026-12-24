package stack

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProxyAnswersOnlyToOurNamesAndPages(t *testing.T) {
	h := hostOriginGuard(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	relay := func(origin string) map[string]string {
		return map[string]string{"Origin": origin, "X-Forwarded-Host": "front.example", "X-Forwarded-Prefix": "/h/box/app/otel-logs"}
	}
	for _, c := range []struct {
		name, method, host string
		headers            map[string]string
		want               int
	}{
		{"exporter", "POST", "127.0.0.1:31415", nil, 200},
		{"container", "POST", "host.containers.internal:31415", nil, 200},
		{"own page", "POST", "localhost:31415", map[string]string{"Origin": "http://localhost:31415"}, 200},
		{"own page through the relay", "POST", "127.0.0.1:31415", relay("https://front.example"), 200},
		{"other site through the relay", "POST", "127.0.0.1:31415", relay("https://outside.example"), 403},
		{"foreign name", "GET", "outside.example:31415", nil, 403},
		{"foreign name, own origin", "GET", "outside.example:31415", map[string]string{"Origin": "http://outside.example:31415"}, 403},
		{"foreign name, forged headers", "GET", "outside.example:31415", relay("https://front.example"), 403},
		{"other site", "POST", "localhost:31415", map[string]string{"Origin": "https://outside.example"}, 403},
		{"other server here", "GET", "localhost:31415", map[string]string{"Origin": "http://localhost:5173"}, 403},
		{"null", "POST", "localhost:31415", map[string]string{"Origin": "null"}, 403},
		{"write from another site without origin", "POST", "localhost:31415", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
	} {
		r := httptest.NewRequest(c.method, "http://localhost/", nil)
		r.Host = c.host
		for k, v := range c.headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, w.Code, c.want)
		}
	}
}
