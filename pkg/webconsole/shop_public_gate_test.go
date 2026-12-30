package webconsole

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/qiangli/yoke/pkg/hostguard"
)

// The real garage-sale shop (SHOP_SRC, from source.sh) behind the real
// gate, door and proxy. SHOP_SRC names a fresh folder made by the
// garage-sale source.sh; without it the test skips. The cloud rows are
// the review table; the direct rows carry no forwarded prefix at all,
// as behind a plain proxy, and must stay anonymous on a public app.
func TestRealShopBehindPublicGate(t *testing.T) {
	src := os.Getenv("SHOP_SRC")
	if src == "" {
		t.Skip("set SHOP_SRC")
	}
	home, xdg := t.TempDir(), t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	const secret = "test-sso-secret-key"
	os.MkdirAll(filepath.Join(xdg, "matrix"), 0o700)
	cfg, _ := json.Marshal(map[string]any{"oauth2_email": "o@example.test", "service_sso": map[string]string{"apps": secret}})
	os.WriteFile(filepath.Join(xdg, "matrix", "agent.json"), cfg, 0o600)
	repo, err := gogit.PlainInit(src, false)
	if err == nil {
		wt, _ := repo.Worktree()
		_ = wt.AddGlob(".")
		if _, err := wt.Commit("shop", &gogit.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@example.test", When: time.Now()}}); err != nil {
			t.Fatal(err)
		}
	}
	p := Panel{Name: "garage-sale", Label: "Garage sale", Path: "/garage-sale/", ShapedSource: src, Auth: AuthPublic, Source: "registered", Available: true}
	h := newServerAppHarness(t, home, p)
	srv := httptest.NewServer(hostguard.Wrap(guardOptions(nil), h.s.root))
	defer srv.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	buyers := http.Header{"X-Forwarded-Prefix": {"/matrix/h/host/app/garage-sale"}}
	owner := func() http.Header { return signedMemberHeaders(secret, "/matrix/h/host/app/apps", "owner", "", "", "o@example.test") }
	call := func(name, path string, hdr http.Header, form url.Values, origin string) (int, string, string) {
		method, body := "GET", io.Reader(nil)
		if form != nil {
			method, body = "POST", strings.NewReader(form.Encode())
		}
		req, _ := http.NewRequest(method, srv.URL+"/garage-sale/"+path, body)
		for k, v := range hdr {
			req.Header[k] = v
		}
		req.Header.Set("X-Forwarded-Host", "front.example")
		req.Header.Set("X-Forwarded-Proto", "https")
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(name, err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		t.Logf("RESULT %-52s %s %d %s", name, method, res.StatusCode, res.Header.Get("Location"))
		return res.StatusCode, string(b), res.Header.Get("Location")
	}
	hidden := func(page, name string) string {
		if m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(page); m != nil {
			return m[1]
		}
		return ""
	}
	// plain sends no forwarded headers at all: the peer is loopback, as
	// behind a bare proxy_pass or a raw forward.
	plain := func(name, path string, form url.Values) int {
		method, body := "GET", io.Reader(nil)
		if form != nil {
			method, body = "POST", strings.NewReader(form.Encode())
		}
		req, _ := http.NewRequest(method, srv.URL+"/garage-sale/"+path, body)
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", srv.URL)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(name, err)
		}
		defer res.Body.Close()
		_, _ = io.ReadAll(res.Body)
		t.Logf("RESULT %-52s %s %d %s", name, method, res.StatusCode, res.Header.Get("Location"))
		return res.StatusCode
	}
	want := func(name string, got, wantCode int) {
		t.Helper()
		if got != wantCode {
			t.Errorf("%s: status = %d, want %d", name, got, wantCode)
		}
	}
	const front = "https://front.example"
	code, page, _ := call("buyer opens the shop", "", buyers, nil, "")
	want("buyer opens the shop", code, http.StatusOK)
	order := url.Values{"name": {"Ann"}, "contact": {"ann@example.test"}, "qty_lamp": {"1"}}
	if n := hidden(page, "reservation"); n != "" {
		order.Set("reservation", n)
	}
	code, _, _ = call("buyer reserves the lamp", "order", buyers, order, front)
	want("buyer reserves the lamp", code, http.StatusOK)
	code, _, _ = call("buyer opens Staff", "staff", buyers, nil, "")
	want("buyer opens Staff", code, http.StatusForbidden)
	want("direct opens Staff with no forwarded prefix", plain("direct opens Staff with no forwarded prefix", "staff", nil), http.StatusForbidden)
	code, staff, _ := call("owner opens Staff through Apps", "staff", owner(), nil, "")
	want("owner opens Staff through Apps", code, http.StatusOK)
	id, tok := hidden(staff, "id"), hidden(staff, "token")
	t.Logf("RESULT order found %v, form token found %v", id != "", tok != "")
	if id == "" || tok == "" {
		t.Fatal("owner Staff page carries no order id or form token")
	}
	pay := url.Values{"id": {id}, "token": {tok}, "action": {"confirm"}}
	want("direct posts the payment with no forwarded prefix", plain("direct posts the payment with no forwarded prefix", "staff/orders/payment", pay), http.StatusForbidden)
	code, _, _ = call("buyer's address posts the payment with a stolen token", "staff/orders/payment", buyers, pay, front)
	want("buyer's address posts the payment with a stolen token", code, http.StatusForbidden)
	code, _, _ = call("another website posts the payment as the owner", "staff/orders/payment", owner(), pay, "https://evil.example")
	want("another website posts the payment as the owner", code, http.StatusForbidden)
	code, _, _ = call("owner records the cash", "staff/orders/payment", owner(), pay, front)
	want("owner records the cash", code, http.StatusSeeOther)
	_, staff, _ = call("owner looks again", "staff", owner(), nil, "")
	paid := regexp.MustCompile(`(?i)\bpaid\b`).MatchString(staff)
	t.Logf("RESULT Staff now says paid: %v", paid)
	if !paid {
		t.Error("Staff does not say paid after the owner records the cash")
	}
	for _, m := range regexp.MustCompile(`(?i)[^<>]*\b(paid|pickup number)\b[^<>]*`).FindAllString(staff, 4) {
		t.Logf("RESULT   text: %s", strings.TrimSpace(m))
	}
}
