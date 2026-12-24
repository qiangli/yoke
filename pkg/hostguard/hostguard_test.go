package hostguard

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOwnName(t *testing.T) {
	const self = "studio.lan.example"
	for host, want := range map[string]bool{
		"localhost": true, "LOCALHOST:8637": true, "localhost.:8637": true,
		"127.0.0.1:8637": true, "192.0.2.7": true, "[::1]:8637": true, "[::1]": true,
		"studio:8637": true, "Studio.local:1": true, "studio.lan.example:8637": true,
		"": false, ":8637": false, ".": false,
		"outside.example:8637": false, "localhost.outside.example": false,
		"127.0.0.1.outside.example": false, "studio.outside.example": false,
		"studio.local.outside.example": false, "outside.example, localhost": false,
		"localhost@outside.example": false, "app.localhost": false,
		// An IPv6 address with a zone is refused; browsers do not send one.
		"[fe80::1%en0]:8637": false, "[fe80::1%25en0]:8637": false, "[fe80::1]:8637": true,
	} {
		if got := ownName(host, self); got != want {
			t.Errorf("%q: got %v, want %v", host, got, want)
		}
	}
	for host, want := range map[string]bool{"localhost": true, "": false, ".local": false, "studio": false} {
		if got := ownName(host, ""); got != want {
			t.Errorf("no own name, %q: got %v, want %v", host, got, want)
		}
	}
}

func TestCheck(t *testing.T) {
	socket := map[string]string{"Upgrade": "websocket"}
	with := func(base map[string]string, kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	relay := Options{AllowOrigin: func(_ *http.Request, o string) bool { return o == "https://relay.example" }}
	listed := Options{Origins: []string{"chrome-extension://abc", "null", ""}}
	for _, c := range []struct {
		name, host string
		tls        bool
		headers    map[string]string
		opts       Options
		want       error
	}{
		{"program", "127.0.0.1:1", false, nil, Options{}, nil},
		{"own page", "localhost:1", false, with(nil, "Origin", "http://localhost:1"), Options{}, nil},
		{"own page, default port", "localhost", false, with(nil, "Origin", "http://localhost"), Options{}, nil},
		{"own page over TLS", "localhost:1", true, with(nil, "Origin", "https://localhost:1"), Options{}, nil},
		{"rebound name", "outside.example:1", false, with(nil, "Origin", "http://outside.example:1"), Options{}, ErrHost},
		{"rebound name, forged headers", "outside.example:1", false, with(nil, "X-Forwarded-Host", "localhost", "Forwarded", "host=localhost"), relay, ErrHost},
		{"rebound name, listed origin", "outside.example:1", false, with(nil, "Origin", "chrome-extension://abc"), listed, ErrHost},
		{"other page", "localhost:1", false, with(nil, "Origin", "https://outside.example"), Options{}, ErrOrigin},
		{"other page, forged headers", "localhost:1", false, with(nil, "Origin", "https://outside.example", "X-Forwarded-Host", "outside.example"), Options{}, ErrOrigin},
		{"other port", "localhost:1", false, with(nil, "Origin", "http://localhost:2"), Options{}, ErrOrigin},
		{"other scheme", "localhost:1", false, with(nil, "Origin", "https://localhost:1"), Options{}, ErrOrigin},
		{"other own name", "localhost:1", false, with(nil, "Origin", "http://127.0.0.1:1"), Options{}, ErrOrigin},
		{"null", "localhost:1", false, with(nil, "Origin", "null"), listed, ErrOrigin},
		{"empty", "localhost:1", false, with(nil, "Origin", ""), listed, ErrOrigin},
		{"listed", "localhost:1", false, with(nil, "Origin", "chrome-extension://abc"), listed, nil},
		{"not listed", "localhost:1", false, with(nil, "Origin", "chrome-extension://abcd"), listed, ErrOrigin},
		{"named by the operator", "desk.example:1", false, with(nil, "Origin", "http://desk.example:1"), Options{Names: []string{"desk.example"}}, nil},
		{"not the operator's name", "other.example:1", false, nil, Options{Names: []string{"desk.example", ""}}, ErrHost},
		{"no name at all", "", false, nil, Options{Names: []string{""}}, ErrHost},
		{"relay", "127.0.0.1:1", false, with(nil, "Origin", "https://relay.example"), relay, nil},
		{"program socket", "127.0.0.1:1", false, socket, Options{}, nil},
		{"own socket", "localhost:1", false, with(socket, "Origin", "http://localhost:1"), Options{}, nil},
		{"other socket", "localhost:1", false, with(socket, "Origin", "http://localhost:2"), Options{}, ErrOrigin},
		{"browser socket without origin", "localhost:1", false, with(socket, "Sec-Fetch-Site", "cross-site"), Options{}, ErrOrigin},
		{"browser agent without origin", "localhost:1", false, with(socket, "User-Agent", "Mozilla/5.0"), Options{}, ErrOrigin},
		{"link from elsewhere", "localhost:1", false, with(nil, "Sec-Fetch-Site", "cross-site", "User-Agent", "Mozilla/5.0"), Options{}, nil},
	} {
		r := httptest.NewRequest("GET", "http://localhost/", nil)
		r.Host = c.host
		if c.tls {
			r.TLS = &tls.ConnectionState{}
		}
		for k, v := range c.headers {
			r.Header.Set(k, v)
		}
		if err := Check(r, c.opts); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
		reached := false
		w := httptest.NewRecorder()
		Wrap(c.opts, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })).ServeHTTP(w, r)
		if reached != (c.want == nil) || (c.want != nil && w.Code != http.StatusForbidden) {
			t.Errorf("%s: reached=%v status=%d", c.name, reached, w.Code)
		}
	}
	write := httptest.NewRequest("POST", "http://localhost:1/", nil)
	for site, want := range map[string]error{"": nil, "none": nil, "same-origin": nil, "same-site": ErrOrigin, "cross-site": ErrOrigin} {
		write.Header.Set("Sec-Fetch-Site", site)
		if err := Check(write, Options{}); !errors.Is(err, want) {
			t.Errorf("write without Origin, Sec-Fetch-Site %q: got %v, want %v", site, err, want)
		}
	}
	for kind, want := range map[string]bool{"application/json": true, "application/json; charset=utf-8": true, "text/plain": false, "text/plain; a=application/json": false, "": false} {
		write.Header.Set("Content-Type", kind)
		if JSONBody(write) != want {
			t.Errorf("JSONBody(%q) != %v", kind, want)
		}
	}
	two := httptest.NewRequest("GET", "http://localhost:1/", nil)
	two.Header["Origin"] = []string{"http://localhost:1", "https://outside.example"}
	if Check(two, Options{}) == nil {
		t.Error("two origins accepted")
	}
}
