package fleet

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
)

func TestTimedShareAccess(t *testing.T) {
	f := cloudboxfake.New(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f.SetNow(func() time.Time { return now })
	const owner = "owner@example.com"
	const email = "member@example.com"
	a, b, c := f.AddOwner(owner), f.AddOwner(email), f.AddOwner("other@example.com")
	f.PairHost(t, a, "studio")
	f.PairHost(t, c, "office")
	member := func(token string, args ...string) map[string]any {
		t.Helper()
		got, _, err := runGrantCommand(t, NewMemberCmd(), append([]string{"--master", f.URL(), "--token", token, "--json"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	join := func(token, who, address string) string {
		t.Helper()
		inv := member(token, "invite", address)
		member(who, "accept", inv["invitation"].(map[string]any)["id"].(string))
		return inv["member"].(map[string]any)["id"].(string)
	}
	alias := join(a, b, email)
	join(a, c, "other@example.com")
	other := join(c, b, email)
	if other == alias {
		t.Fatal("alias reused across owners")
	}
	f.SetMemberEmailConsent(owner, email, false)
	run := func(token string, args ...string) (map[string]any, string, error) {
		t.Helper()
		return runGrantCommand(t, NewShareCmd(), append([]string{"--master", f.URL(), "--token", token}, args...)...)
	}
	grant := func(flag, value string) string {
		t.Helper()
		out, raw, err := run(a, "add", "studio/board", flag, value, "--for", "30d", "--json")
		if err != nil || strings.Contains(raw, email) {
			t.Fatalf("grant: %s %v", raw, err)
		}
		s := out["share"].(map[string]any)
		if s["alias"] != alias || s["expires_at"] != now.Add(30*24*time.Hour).Format(time.RFC3339Nano) {
			t.Fatal(s)
		}
		return s["id"].(string)
	}
	if _, _, err := run(a, "add", "studio/board", "--email", email, "--for", "1d"); err == nil {
		t.Fatal("email without consent")
	}
	if _, _, err := run(c, "add", "office/board", "--alias", alias, "--for", "1d"); err == nil {
		t.Fatal("cross-owner alias")
	}
	if _, _, err := run(c, "add", "studio/board", "--alias", other, "--for", "1d"); err == nil {
		t.Fatal("foreign host")
	}
	id := grant("--alias", alias)
	if !f.CanReach(email, "studio", "board") || f.CanReach("other@example.com", "studio", "board") || f.CanReach(email, "studio", "shell") {
		t.Fatal("wrong app audience")
	}
	if _, raw, err := run(a, "who", "studio/board"); err != nil || strings.TrimSpace(raw) != alias {
		t.Fatalf("who: %q %v", raw, err)
	}
	if _, raw, err := run(a, "ls", "studio"); err != nil || !strings.Contains(raw, alias) || !strings.Contains(raw, "expires") || strings.Contains(raw, email) {
		t.Fatalf("ls: %q %v", raw, err)
	}
	if _, _, err := run(a, "add", "studio/board", "--email", "other@example.com"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30*24*time.Hour - time.Nanosecond)
	if !f.CanReach(email, "studio", "board") {
		t.Fatal("expired too early")
	}
	now = now.Add(time.Nanosecond)
	if f.CanReach(email, "studio", "board") || !f.CanReach("other@example.com", "studio", "board") {
		t.Fatal("expiry boundary or permanent grant")
	}
	if _, raw, err := run(a, "who", "studio/board"); err != nil || strings.Contains(raw, alias) {
		t.Fatalf("expired who: %q %v", raw, err)
	}
	if grant("--alias", alias) != id || !f.CanReach(email, "studio", "board") {
		t.Fatal("renewal failed")
	}
	f.SetMemberEmailConsent(owner, email, true)
	if grant("--email", email) != id {
		t.Fatal("email did not renew same alias")
	}
	f.SetMemberEmailConsent(owner, email, false)
	if _, _, err := run(a, "add", "studio/board", "--email", email, "--for", "1d"); err == nil {
		t.Fatal("revoked consent")
	}
	if _, _, err := run(a, "rm", "studio/board", id); err != nil || f.CanReach(email, "studio", "board") {
		t.Fatalf("revoke: %v", err)
	}
}

func TestTimedShareLegacyServer(t *testing.T) {
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.URL.Path != "/api/v1/hosts/studio/shares/timed" {
			t.Errorf("unexpected fallback %s %s", r.Method, r.URL.Path)
		}
		http.NotFound(w, r)
	}))
	defer old.Close()
	run := func(args ...string) (map[string]any, string, error) {
		return runGrantCommand(t, NewShareCmd(), append([]string{"--master", old.URL, "--token", "owner", "add", "studio/board"}, args...)...)
	}
	if _, _, err := run("--alias", "mem_1", "--for", "30d"); err == nil {
		t.Fatal("legacy server accepted timed grant")
	}
	if got, _, err := run("--alias", "mem_1", "--for", "30d", "--dry-run"); err != nil || got["method"] != "PUT" {
		t.Fatal(got, err)
	}
	for _, args := range [][]string{
		{"--alias", "mem_1"}, {"--alias=", "--for", "30d"}, {"--email", "m@example.com", "--for="}, {"--for", "30d"},
		{"--email", "m@example.com", "--for", "0d"}, {"--alias", "mem_1", "--for", "-1h"}, {"--alias", "mem_1", "--for", "999999999d"},
		{"--alias", "mem_1", "--group", "team", "--for", "30d"}, {"--alias", "mem_1", "--email", "m@example.com", "--for", "30d"},
	} {
		if _, _, err := run(append(args, "--dry-run")...); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
