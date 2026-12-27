// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/weave"
)

func allowTestPhone(t *testing.T, s *server) {
	t.Helper()
	if s.opts.phone == nil {
		s.opts.phone = newPhoneAccess(filepath.Join(t.TempDir(), "test"), 0)
		s.opts.phone.allowed = "test-network"
	}
}

func phoneTeamWriteCookie(t *testing.T, s *server, scope ...string) (string, *http.Cookie) {
	t.Helper()
	allowTestPhone(t, s)
	if s.pairing == nil {
		s.pairing = newPairStore(filepath.Join(t.TempDir(), "pairing.json"))
	}
	tok, secret, err := s.pairing.issueTicket(scope, time.Hour, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// Preserve exact scope requested when testing legacy "team"-only passes.
	if !slices.Contains(scope, scopeTeamWrite) {
		_ = s.pairing.mutate(func(st *pairState) error {
			for i := range st.Tickets {
				if st.Tickets[i].ID == tok.ID {
					st.Tickets[i].Scope = append([]string(nil), scope...)
					st.Tickets[i].TeamRead = slices.Contains(scope, "team")
					st.Tickets[i].TeamWrite = false
				}
			}
			return nil
		})
	}
	d, err := s.pairing.redeem(secret, "Pocket Phone", "browser")
	if err != nil {
		t.Fatal(err)
	}
	ses, err := s.sessions.Mint(deviceSubject(currentOSUser(), d.ID))
	if err != nil {
		t.Fatal(err)
	}
	return d.ID, &http.Cookie{Name: sessionCookie, Value: ses}
}

func managedPhoneReq(method, target, body string, c *http.Cookie) *http.Request {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, "http://192.0.2.10:22786"+target, rdr)
	r.Host = "192.0.2.10:22786"
	r.Header.Set("Origin", "http://192.0.2.10:22786")
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if c != nil {
		r.AddCookie(c)
	}
	ctx := context.WithValue(r.Context(), phoneConnKey{}, &phoneConn{})
	return r.WithContext(ctx)
}

func TestPhoneTeamWriteNewCodeCarriesBoth(t *testing.T) {
	_, s, _, _ := setupTeamTestEnv(t)
	if s.pairing == nil {
		s.pairing = newPairStore(filepath.Join(t.TempDir(), "pairing.json"))
	}
	tok, _, err := s.pairing.issueTicket([]string{"team", "today"}, time.Hour, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(tok.Scope, "team") || !slices.Contains(tok.Scope, scopeTeamWrite) {
		t.Fatalf("new team ticket scopes = %v, want both team and %s", tok.Scope, scopeTeamWrite)
	}
	if !tok.TeamRead || !tok.TeamWrite {
		t.Fatalf("new team ticket flags = TeamRead:%v TeamWrite:%v, want both true", tok.TeamRead, tok.TeamWrite)
	}
}

func TestPhoneTeamWriteScopeWithoutTeamInvalid(t *testing.T) {
	if err := ValidateScope([]string{scopeTeamWrite}, Discover()); err == nil {
		t.Fatalf("ValidateScope([%s]) = nil, want error (team:write without team)", scopeTeamWrite)
	}
	if err := ValidateScope([]string{"team", scopeTeamWrite}, Discover()); err != nil {
		t.Fatalf("ValidateScope([team, %s]) = %v, want nil", scopeTeamWrite, err)
	}
}

func TestPhoneTeamWriteGrantOldPassDenied(t *testing.T) {
	h, s, _, _ := setupTeamTestEnv(t)
	id, old := phoneTeamWriteCookie(t, s, "team", "today")
	if err := s.pairing.mutate(func(st *pairState) error {
		for i := range st.Devices {
			d := &st.Devices[i]
			if d.ID == id {
				d.Name = "Renamed"
				d.Expires = d.Expires.Add(time.Minute)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.pairing.issueTicket([]string{"team", "today"}, time.Hour, time.Minute); err != nil {
		t.Fatal(err)
	}

	// Read still works and stays read-only.
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, managedPhoneReq(http.MethodGet, "/api/team", "", old))
	if rw.Code != http.StatusOK {
		t.Fatalf("old pass GET /api/team = %d %s, want 200", rw.Code, rw.Body.String())
	}
	if !strings.Contains(rw.Body.String(), `"read_only":true`) {
		t.Fatalf("old pass GET /api/team missing read_only:true: %s", rw.Body.String())
	}

	// All write routes stay refused.
	for _, tc := range []struct{ path, body string }{
		{"/api/team/add", `{"name":"claude"}`},
		{"/api/team/stop", `{"name":"claude"}`},
		{"/api/team/remove", `{"name":"claude"}`},
		{"/api/today/chat/session", `{"name":"claude","task":"check","sprint":"sp-1","request_id":"req-1"}`},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, managedPhoneReq(http.MethodPost, tc.path, tc.body, old))
		if w.Code != http.StatusForbidden {
			t.Errorf("old pass POST %s = %d %s, want 403", tc.path, w.Code, w.Body.String())
		}
	}
}

func TestPhoneTeamWriteRequiresManagedListenerAndRefusesCloudRelay(t *testing.T) {
	h, s, _, _ := setupTeamTestEnv(t)
	_, c := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite, "today")

	for _, tc := range []struct {
		name string
		hdr  string
		val  string
	}{
		{"no-managed-listener", "", ""},
		{"cloud-relay", coopauth.HdrForwardedPrefix, "/cloud"},
		{"proxy-forwarded", "X-Forwarded-For", "203.0.113.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://192.0.2.10:22786/api/team/add", strings.NewReader(`{"name":"claude"}`))
			r.Host = "192.0.2.10:22786"
			r.Header.Set("Origin", "http://192.0.2.10:22786")
			r.Header.Set("Content-Type", "application/json")
			if tc.hdr != "" {
				r = r.WithContext(context.WithValue(r.Context(), phoneConnKey{}, &phoneConn{}))
				// Relay traffic reaches the console over loopback. Other peers have trust headers stripped.
				r.RemoteAddr = "127.0.0.1:1234"
				r.Header.Set(tc.hdr, tc.val)
			}
			r.AddCookie(c)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s POST /api/team/add = %d %s, want 403", tc.name, w.Code, w.Body.String())
			}
		})
	}
}

func TestPhoneTeamWriteExcludedActionsRefused(t *testing.T) {
	h, s, _, _ := setupTeamTestEnv(t)
	_, c := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite, "today")

	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/today/chat/assistant", `{"name":"claude"}`},
		{http.MethodPost, "/api/pair", `{}`},
		{http.MethodPost, "/api/phone/access", `{"enabled":false}`},
		{http.MethodPost, "/api/shape/apply", `{}`},
		{http.MethodPost, "/api/approve/allow", `{}`},
		{http.MethodGet, "/term/", ``},
		{http.MethodDelete, "/api/team/add", `{}`},
		{http.MethodPost, "/api/team/other", `{}`},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, managedPhoneReq(tc.method, tc.path, tc.body, c))
		if w.Code >= 200 && w.Code < 300 {
			t.Errorf("excluded %s %s unexpectedly succeeded: %d %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func TestPhoneTeamWriteBodyAndOriginChecks(t *testing.T) {
	h, s, _, _ := setupTeamTestEnv(t)
	_, c := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite, "today")

	// Wrong Content-Type refused with 415.
	r := managedPhoneReq(http.MethodPost, "/api/team/add", `{"name":"claude"}`, c)
	r.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain POST /api/team/add = %d %s, want 415", w.Code, w.Body.String())
	}

	// Foreign Origin refused with 403.
	r = managedPhoneReq(http.MethodPost, "/api/team/add", `{"name":"claude"}`, c)
	r.Header.Set("Origin", "http://evil.invalid")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("foreign origin POST /api/team/add = %d %s, want 403", w.Code, w.Body.String())
	}

	// Unknown JSON field refused with 400.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, managedPhoneReq(http.MethodPost, "/api/team/add", `{"name":"claude","extra":1}`, c))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown field POST /api/team/add = %d %s, want 400", w.Code, w.Body.String())
	}
}

func TestPhoneStartRestrictions(t *testing.T) {
	h, s, _, _ := setupTeamTestEnv(t)
	_, onlyTeamWrite := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite)
	_, onlyToday := phoneTeamWriteCookie(t, s, "today")
	_, both := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite, "today")

	for _, tc := range []struct {
		name string
		ck   *http.Cookie
		body string
		want int
		msg  string
	}{
		{"only-team-write", onlyTeamWrite, `{"name":"m","task":"t","sprint":"sp-1","request_id":"r1"}`, 403, ""},
		{"only-today", onlyToday, `{"name":"m","task":"t","sprint":"sp-1","request_id":"r2"}`, 403, ""},
		{"unattended-refused", both, `{"name":"m","task":"t","sprint":"sp-1","unattended":true,"request_id":"r3"}`, 403, "without asking"},
		{"folder-refused", both, `{"name":"m","task":"t","project":"/tmp/repo","request_id":"r4"}`, 403, "sprint, not a folder"},
		// Without a sprint the computer picks the folder; only the unknown member is refused.
		{"no-sprint", both, `{"name":"m","task":"t","request_id":"r5"}`, 400, "available member"},
		{"missing-request-id", both, `{"name":"m","task":"t","sprint":"sp-1"}`, 400, "request"},
		{"bad-request-id-chars", both, `{"name":"m","task":"t","sprint":"sp-1","request_id":"bad id!"}`, 400, "request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, managedPhoneReq(http.MethodPost, "/api/today/chat/session", tc.body, tc.ck))
			if w.Code != tc.want {
				t.Fatalf("%s: got %d %s, want %d", tc.name, w.Code, w.Body.String(), tc.want)
			}
			if tc.msg != "" && !strings.Contains(strings.ToLower(w.Body.String()), strings.ToLower(tc.msg)) {
				t.Fatalf("%s: body %q missing %q", tc.name, w.Body.String(), tc.msg)
			}
		})
	}
}

func TestPhoneStartChoicesStrippedOfFolders(t *testing.T) {
	h, s, _, _ := setupTeamTestEnv(t)
	oldSprints := weaveTodaySprints
	t.Cleanup(func() { weaveTodaySprints = oldSprints })
	weaveTodaySprints = func() ([]weave.TodaySprint, error) {
		return []weave.TodaySprint{{UUID: "sp-1", Number: 986, Title: "Phone work", Root: "/secret/path/repo", Goal: "secret goal"}}, nil
	}
	_, c := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite, "today")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, managedPhoneReq(http.MethodGet, "/api/today/chat/projects", "", c))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/today/chat/projects = %d %s", w.Code, w.Body.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want 1 sprint only (no project list)", rows)
	}
	if strings.Contains(w.Body.String(), "/secret/path") || strings.Contains(w.Body.String(), "secret goal") {
		t.Fatalf("phone sprint list leaked folder/goal: %s", w.Body.String())
	}
	for k := range rows[0] {
		if k != "id" && k != "name" && k != "number" {
			t.Errorf("unexpected field %q in phone sprint row: %+v", k, rows[0])
		}
	}
}

func TestPhoneTeamWriteAuditAndRevokedBetweenGateAndAction(t *testing.T) {
	h, s, _, pool := setupTeamTestEnv(t)
	if _, err := pool.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	devID, c := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite, "today")

	var mu sync.Mutex
	var events []map[string]string
	oldAudit := phoneAuditWrite
	oldHook := s.phoneBeforeActionHook
	oldSprints := weaveTodaySprints
	t.Cleanup(func() {
		phoneAuditWrite = oldAudit
		s.phoneBeforeActionHook = oldHook
		weaveTodaySprints = oldSprints
	})
	phoneAuditWrite = func(event string, fields map[string]string) {
		mu.Lock()
		defer mu.Unlock()
		cp := map[string]string{"event": event}
		for k, v := range fields {
			cp[k] = v
		}
		events = append(events, cp)
	}
	weaveTodaySprints = func() ([]weave.TodaySprint, error) {
		return []weave.TodaySprint{{UUID: "sp-1", Number: 986, Title: "Sprint", Root: t.TempDir()}}, nil
	}
	// revoke device BETWEEN gate and action.
	s.phoneBeforeActionHook = func(action string) {
		_, _ = s.pairing.revoke(devID)
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, managedPhoneReq(http.MethodPost, "/api/today/chat/session", `{"name":"yara-tm","task":"go","sprint":"sp-1","request_id":"req-rev"}`, c))
	if w.Code != http.StatusForbidden {
		t.Fatalf("revoked between gate and action = %d %s, want 403", w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, ev := range events {
		if ev["device"] == devID && ev["device_name"] == "Pocket Phone" && ev["outcome"] == "refused_revoked" {
			found = true
		}
	}
	if !found {
		t.Fatalf("audit missing phone id/name refusal event: %+v", events)
	}
	// panicking audit writer does not break request handling.
	phoneAuditWrite = func(string, map[string]string) { panic("audit disk full") }
	s.phoneBeforeActionHook = nil
	w = httptest.NewRecorder()
	h.ServeHTTP(w, managedPhoneReq(http.MethodPost, "/api/team/add", `{"name":"yara-tm"}`, c))
	if w.Code != http.StatusForbidden {
		t.Fatalf("after revoke + audit panic = %d %s, want 403", w.Code, w.Body.String())
	}
}

func TestPhoneStartTrackerConcurrentAndGlobalLimit(t *testing.T) {
	var tr phoneStartTracker
	now := time.Now()
	tr.now = func() time.Time { return now }

	// two concurrent claims for the same (device, request_id):
	// only one owns the start, the other waits and gets the first result.
	var starts atomic.Int32
	var wg sync.WaitGroup
	gotOwner := make(chan bool, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fl, owner := tr.claim("p1", "dup-1")
			gotOwner <- owner
			if owner {
				starts.Add(1)
				time.Sleep(25 * time.Millisecond)
				tr.release("p1", "dup-1", fl, true, phoneStartOutcome{status: 201, body: map[string]any{"ok": true}})
				return
			}
			<-fl.done
			if fl.res.status != 201 {
				t.Errorf("waiter got res=%+v, want 201", fl.res)
			}
		}()
	}
	wg.Wait()
	if starts.Load() != 1 {
		t.Fatalf("concurrent duplicate started %d times, want 1", starts.Load())
	}

	// Failed start is NOT kept as success.
	fl, owner := tr.claim("p1", "fail-1")
	if !owner {
		t.Fatal("expected owner for fail-1")
	}
	tr.release("p1", "fail-1", fl, false, phoneStartOutcome{})
	if _, retryOwner := tr.claim("p1", "fail-1"); !retryOwner {
		t.Fatal("failed start stayed cached; expected retry to claim ownership")
	}

	// global 5/10m limit counts ALL phones together.
	for range 5 {
		if msg, ok := tr.reserveStart(); !ok {
			t.Fatalf("unexpected limit hit: %s", msg)
		}
		tr.finishStart(true)
	}
	if msg, ok := tr.reserveStart(); ok || !strings.Contains(msg, "Try again in") {
		t.Fatalf("6th global start: ok=%v msg=%q, want refused with Try again in", ok, msg)
	}
	// After 10 minutes, window resets.
	now = now.Add(11 * time.Minute)
	if msg, ok := tr.reserveStart(); !ok {
		t.Fatalf("after 11m still limited: %s", msg)
	}
}

func TestPhoneTeamAuditEarlyRefusals(t *testing.T) {
	h, s, _, _ := setupTeamTestEnv(t)
	id, c := phoneTeamWriteCookie(t, s, "team", scopeTeamWrite, "today")
	old := phoneAuditWrite
	defer func() { phoneAuditWrite = old }()
	for _, route := range []string{"/api/team/add", "/api/team/stop", "/api/team/remove", "/api/today/chat/session"} {
		count := 0
		phoneAuditWrite = func(event string, fields map[string]string) {
			count++
			if fields["device"] != id || fields["device_name"] != "Pocket Phone" || !strings.HasPrefix(fields["outcome"], "refused") || fields["member"] != "" {
				t.Errorf("bad audit for %s: %s %v", route, event, fields)
			}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, managedPhoneReq(http.MethodPost, route, `{"name":"private input","task":"private task","extra":true}`, c))
		if w.Code != 400 || count != 1 {
			t.Errorf("%s status %d, got %d audits", route, w.Code, count)
		}
	}
}
