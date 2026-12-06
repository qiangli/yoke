package cloudboxfake

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type call struct {
	t    *testing.T
	base string
}

// do sends one request and decodes the JSON response into a generic map.
func (c call) do(method, path, tok string, body any, hdr ...string) (int, map[string]any, http.Header) {
	c.t.Helper()
	var rdr io.Reader
	if raw, ok := body.(json.RawMessage); ok {
		rdr = bytes.NewReader(raw)
	} else if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, rdr)
	if err != nil {
		c.t.Fatal(err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			c.t.Fatalf("%s %s: non-JSON body %q", method, path, raw)
		}
	}
	return resp.StatusCode, out, resp.Header
}

func (c call) want(status int, method, path, tok string, body any, hdr ...string) map[string]any {
	c.t.Helper()
	got, out, _ := c.do(method, path, tok, body, hdr...)
	if got != status {
		c.t.Fatalf("%s %s: status %d, want %d (body %v)", method, path, got, status, out)
	}
	return out
}

func (c call) wantErr(status int, code, method, path, tok string, body any) {
	c.t.Helper()
	out := c.want(status, method, path, tok, body)
	if out["code"] != code || out["error"] == "" {
		c.t.Fatalf("%s %s: envelope %v, want code %q", method, path, out, code)
	}
}

func obj(m map[string]any, k string) map[string]any { v, _ := m[k].(map[string]any); return v }
func list(m map[string]any, k string) []any         { v, _ := m[k].([]any); return v }
func str(m map[string]any, k string) string         { v, _ := m[k].(string); return v }

func TestCircleNamesOwnerDefined(t *testing.T) {
	f := New(t)
	alice, bob := f.AddOwner("alice@example.com"), f.AddOwner("bob@example.com")
	m := call{t, f.URL()}

	// Reserved and malformed names fail closed with an actionable reason.
	for _, circle := range []string{"public", "owner", "Bad Circle", "team:ops", "UPPER", "under_score", "a23456789012345678901234567890123"} {
		m.wantErr(422, "invalid_circle", "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com", "circle": circle})
	}
	got := m.want(422, "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com", "circle": "public"})
	if msg := str(got, "error"); !strings.Contains(msg, "reserved") || !strings.Contains(msg, "family") {
		t.Fatalf("reserved error not actionable: %q", msg)
	}

	// A custom circle round-trips: invite, set, ls filter.
	add := m.want(201, "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com", "circle": "hiking-club"})
	mem := obj(add, "member")
	if str(mem, "circle") != "hiking-club" {
		t.Fatalf("custom circle member = %v", mem)
	}
	if got := list(m.want(200, "GET", "/api/v1/members?circle=hiking-club", alice, nil), "members"); len(got) != 1 {
		t.Fatalf("ls circle=hiking-club = %v", got)
	}
	p := m.want(200, "PATCH", "/api/v1/members/"+str(mem, "id"), alice, map[string]string{"circle": "x1"})
	if str(obj(p, "member"), "circle") != "x1" {
		t.Fatalf("patch to custom circle = %v", p)
	}
	if got := list(m.want(200, "GET", "/api/v1/members?circle=hiking-club", alice, nil), "members"); len(got) != 0 {
		t.Fatalf("ls old circle after set = %v", got)
	}
	// The invitee files the reverse row under their own custom circle.
	acc := m.want(200, "POST", "/api/v1/member/invitations/"+str(obj(add, "invitation"), "id")+"/accept", bob, map[string]string{"circle": "work-2026"})
	if rev := obj(acc, "reverse"); str(rev, "circle") != "work-2026" {
		t.Fatalf("reverse row custom circle = %v", rev)
	}
	m.wantErr(422, "invalid_circle", "PATCH", "/api/v1/members/"+str(mem, "id"), alice, map[string]string{"circle": "owner"})
}

func TestMembersMutualAccept(t *testing.T) {
	f := New(t)
	alice, bob := f.AddOwner("alice@example.com"), f.AddOwner("bob@example.com")
	m := call{t, f.URL()}

	m.wantErr(401, "unauthorized", "GET", "/api/v1/members", "", nil)
	ro := f.AddToken("alice@example.com", ScopeMembersRead)
	m.wantErr(403, "insufficient_scope", "POST", "/api/v1/members", ro, map[string]string{"email": "bob@example.com"})
	m.wantErr(422, "invalid_circle", "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com", "circle": "Bad Circle"})
	m.wantErr(422, "invalid_circle", "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com", "circle": "team:ops"})
	m.wantErr(422, "self_member", "POST", "/api/v1/members", alice, map[string]string{"email": "alice@example.com"})
	m.wantErr(400, "bad_request", "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com", "circel": "x"})

	add := m.want(201, "POST", "/api/v1/members", alice, map[string]string{"email": "Bob@example.com", "circle": "family"})
	mem, inv := obj(add, "member"), obj(add, "invitation")
	if str(mem, "status") != "pending" || str(mem, "circle") != "family" || str(mem, "email") != "bob@example.com" || mem["mutual"] != false {
		t.Fatalf("member = %v", mem)
	}
	// Natural idempotency: same email is 200 and does not change the circle.
	again := obj(m.want(200, "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com", "circle": "team"}), "member")
	if str(again, "id") != str(mem, "id") || str(again, "circle") != "family" {
		t.Fatalf("re-add = %v", again)
	}

	invs := list(m.want(200, "GET", "/api/v1/member/invitations", bob, nil), "invitations")
	if len(invs) != 1 || str(invs[0].(map[string]any), "from_email") != "alice@example.com" || str(invs[0].(map[string]any), "status") != "pending" {
		t.Fatalf("invitations = %v", invs)
	}
	if _, leaked := invs[0].(map[string]any)["circle"]; leaked {
		t.Fatalf("invitation discloses the inviter's circle: %v", invs[0])
	}
	// Someone else cannot accept it, and cannot even see it exists.
	carol := f.AddOwner("carol@example.com")
	m.wantErr(404, "not_found", "POST", "/api/v1/member/invitations/"+str(inv, "id")+"/accept", carol, nil)

	acc := m.want(200, "POST", "/api/v1/member/invitations/"+str(inv, "id")+"/accept", bob, map[string]string{"circle": "friend"})
	if fwd := obj(acc, "member"); str(fwd, "status") != "active" || fwd["mutual"] != true {
		t.Fatalf("forward row = %v", obj(acc, "member"))
	}
	rev := obj(acc, "reverse")
	if str(rev, "email") != "alice@example.com" || str(rev, "circle") != "friend" || str(rev, "status") != "active" || rev["mutual"] != true {
		t.Fatalf("reverse row = %v", rev)
	}
	acc2 := m.want(200, "POST", "/api/v1/member/invitations/"+str(inv, "id")+"/accept", bob, map[string]string{"circle": "team"})
	if str(obj(acc2, "reverse"), "id") != str(rev, "id") || str(obj(acc2, "reverse"), "circle") != "friend" {
		t.Fatalf("replayed accept changed the reverse row: %v", acc2)
	}

	_, of, hdr := m.do("GET", "/api/v1/members/of", bob, nil)
	rows := list(of, "of")
	if len(rows) != 1 || str(rows[0].(map[string]any), "owner_email") != "alice@example.com" || rows[0].(map[string]any)["mutual"] != true {
		t.Fatalf("members/of = %v", of)
	}
	if _, leaked := rows[0].(map[string]any)["circle"]; leaked {
		t.Fatalf("members/of discloses the owner's circle: %v", rows[0])
	}
	if hdr.Get("Cache-Control") != "private, max-age=30" {
		t.Fatalf("members/of Cache-Control = %q", hdr.Get("Cache-Control"))
	}
	if got := list(m.want(200, "GET", "/api/v1/members?circle=friend", bob, nil), "members"); len(got) != 1 {
		t.Fatalf("bob members?circle=friends = %v", got)
	}

	p := m.want(200, "PATCH", "/api/v1/members/"+str(mem, "id"), alice, map[string]string{"circle": "team"})
	if str(obj(p, "member"), "circle") != "team" {
		t.Fatalf("patch = %v", p)
	}
	m.wantErr(404, "not_found", "PATCH", "/api/v1/members/"+str(mem, "id"), bob, map[string]string{"circle": "x"})

	m.want(204, "DELETE", "/api/v1/members/"+str(mem, "id"), alice, nil)
	m.want(204, "DELETE", "/api/v1/members/"+str(mem, "id"), alice, nil)
	if got := list(m.want(200, "GET", "/api/v1/members", alice, nil), "members"); len(got) != 0 {
		t.Fatalf("alice members after delete = %v", got)
	}
	// Each side owns its list: bob's reverse row survives, but deleting
	// either row ends the membership.
	got := list(m.want(200, "GET", "/api/v1/members", bob, nil), "members")
	if len(got) != 1 || got[0].(map[string]any)["mutual"] != false {
		t.Fatalf("bob members after alice delete = %v", got)
	}
}

func TestMemberLeavesByDeletingReverseRow(t *testing.T) {
	f := New(t)
	alice, bob := f.AddOwner("alice@example.com"), f.AddOwner("bob@example.com")
	m := call{t, f.URL()}
	add := m.want(201, "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com"})
	if c := str(obj(add, "member"), "circle"); c != DefaultCircle {
		t.Fatalf("default circle = %q, want %q", c, DefaultCircle)
	}
	rev := obj(m.want(200, "POST", "/api/v1/member/invitations/"+str(obj(add, "invitation"), "id")+"/accept", bob, nil), "reverse")
	if str(rev, "circle") != DefaultCircle {
		t.Fatalf("reverse row circle = %v, want guest", rev)
	}
	m.want(204, "DELETE", "/api/v1/members/"+str(rev, "id"), bob, nil)
	if got := list(m.want(200, "GET", "/api/v1/members", alice, nil), "members"); len(got) != 1 || got[0].(map[string]any)["mutual"] != false {
		t.Fatalf("alice members after bob leaves = %v", got)
	}
	if rows := list(m.want(200, "GET", "/api/v1/members/of", bob, nil), "of"); len(rows) != 1 || rows[0].(map[string]any)["mutual"] != false {
		t.Fatalf("bob members/of after leaving = %v", rows)
	}
}

// pairHost pairs a host for owner and returns its host token.
func pairHost(m call, owner, host string) string {
	m.t.Helper()
	code := str(m.want(201, "POST", "/api/v1/hosts/invites", owner, nil), "code")
	return str(m.want(201, "POST", "/api/v1/hosts/pair", "", map[string]string{"code": code, "host": host}), "token")
}

func TestCrossOwnerAttachRequiresMutual(t *testing.T) {
	f := New(t)
	alice, bob := f.AddOwner("alice@example.com"), f.AddOwner("bob@example.com")
	sat := f.AddSatellite(t, "alice@example.com", "zoo")
	m := call{t, f.URL()}
	bobHost := pairHost(m, bob, "bobbox")

	// No membership, then a pending one: the satellite does not exist for bob.
	m.wantErr(404, "not_found", "POST", "/api/v1/satellites/"+sat+"/attach", bobHost, nil)
	inv := obj(m.want(201, "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com", "circle": "friend"}), "invitation")
	m.wantErr(404, "not_found", "POST", "/api/v1/satellites/"+sat+"/attach", bobHost, nil)
	if sats := list(m.want(200, "GET", "/api/v1/satellites", bobHost, nil), "satellites"); len(sats) != 0 {
		t.Fatalf("pending member sees satellites: %v", sats)
	}

	m.want(200, "POST", "/api/v1/member/invitations/"+str(inv, "id")+"/accept", bob, nil)
	at := m.want(201, "POST", "/api/v1/satellites/"+sat+"/attach", bobHost, nil)
	s := call{t, str(obj(at, "satellite"), "endpoint")}
	s.want(201, "POST", "/api/v1/hosts/attach", str(at, "attach_token"), map[string]string{"host": "bobbox"})
	// The satellite's owner sees the attachment of a host that is not theirs.
	as := list(m.want(200, "GET", "/api/v1/satellites/assignment?satellite="+sat, alice, nil), "assignments")
	if len(as) != 1 || str(as[0].(map[string]any), "host") != "bobbox" || str(as[0].(map[string]any), "state") != "attached" {
		t.Fatalf("satellite owner's assignments = %v", as)
	}
	// Ending the membership (either row) detaches the cross-owner host.
	mine := list(m.want(200, "GET", "/api/v1/members", bob, nil), "members")
	m.want(204, "DELETE", "/api/v1/members/"+str(mine[0].(map[string]any), "id"), bob, nil)
	if as := list(m.want(200, "GET", "/api/v1/satellites/assignment", alice, nil), "assignments"); len(as) != 0 {
		t.Fatalf("assignments after membership ended = %v", as)
	}
	m.wantErr(404, "not_found", "POST", "/api/v1/satellites/"+sat+"/attach", bobHost, nil)
}

func TestInvitationExpires(t *testing.T) {
	f := New(t)
	alice, bob := f.AddOwner("alice@example.com"), f.AddOwner("bob@example.com")
	m := call{t, f.URL()}
	inv := obj(m.want(201, "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com"}), "invitation")
	later := time.Now().Add(InvitationTTL + time.Hour)
	f.SetNow(func() time.Time { return later })
	m.wantErr(410, "invitation_expired", "POST", "/api/v1/member/invitations/"+str(inv, "id")+"/accept", bob, nil)
}

func TestIdempotencyKey(t *testing.T) {
	f := New(t)
	alice := f.AddOwner("alice@example.com")
	m := call{t, f.URL()}
	a := m.want(201, "POST", "/api/v1/hosts/invites", alice, nil, "Idempotency-Key", "k1")
	b := m.want(201, "POST", "/api/v1/hosts/invites", alice, nil, "Idempotency-Key", "k1")
	if a["code"] != b["code"] {
		t.Fatalf("replay minted a new code: %v vs %v", a, b)
	}
	m.want(201, "POST", "/api/v1/members", alice, map[string]string{"email": "x@example.com"}, "Idempotency-Key", "k2")
	got := m.want(422, "POST", "/api/v1/members", alice, map[string]string{"email": "y@example.com"}, "Idempotency-Key", "k2")
	if got["code"] != "idempotency_mismatch" {
		t.Fatalf("mismatch = %v", got)
	}
}

func TestPairAttachDetach(t *testing.T) {
	f := New(t)
	alice := f.AddOwner("alice@example.com")
	sat1 := f.AddSatellite(t, "alice@example.com", "zoo")
	sat2 := f.AddSatellite(t, "alice@example.com", "lab")
	m := call{t, f.URL()}

	// Pair once — identity only.
	code := str(m.want(201, "POST", "/api/v1/hosts/invites", alice, nil), "code")
	pairBody := map[string]string{"code": code, "host": "studio", "os": "darwin", "arch": "arm64"}
	pr := m.want(201, "POST", "/api/v1/hosts/pair", "", pairBody)
	if pr["tunnel"] != false || str(obj(pr, "host"), "owner_email") != "alice@example.com" {
		t.Fatalf("pair = %v", pr)
	}
	host := str(pr, "token")
	if again := m.want(200, "POST", "/api/v1/hosts/pair", "", pairBody); str(again, "token") != host {
		t.Fatalf("pair retry = %v", again)
	}
	m.wantErr(409, "code_consumed", "POST", "/api/v1/hosts/pair", "", map[string]string{"code": code, "host": "other"})
	m.wantErr(401, "invalid_code", "POST", "/api/v1/hosts/pair", "", map[string]string{"code": "nope", "host": "x"})

	// Host Bearer satellite list.
	sats := list(m.want(200, "GET", "/api/v1/satellites", host, nil), "satellites")
	if len(sats) != 2 || sats[0].(map[string]any)["attached"] != false {
		t.Fatalf("host satellites = %v", sats)
	}
	// Pairing can read contacts, while membership writes keep their scope check.
	m.want(200, "GET", "/api/v1/members", host, nil)
	m.want(200, "GET", "/api/v1/members/of", host, nil)
	m.wantErr(403, "insufficient_scope", "POST", "/api/v1/members", host, map[string]string{"email": "bob@example.com"})

	// Attach: master issues the attach token, the satellite redeems it.
	at := m.want(201, "POST", "/api/v1/satellites/"+sat1+"/attach", host, nil)
	endpoint := str(obj(at, "satellite"), "endpoint")
	s := call{t, endpoint}
	if as := list(m.want(200, "GET", "/api/v1/satellites/assignment", alice, nil), "assignments"); len(as) != 1 || str(as[0].(map[string]any), "state") != "pending" {
		t.Fatalf("assignment before redeem = %v", as)
	}
	s.wantErr(422, "host_mismatch", "POST", "/api/v1/hosts/attach", str(at, "attach_token"), map[string]string{"host": "intruder"})
	body := map[string]string{"host": "studio", "os": "darwin"}
	red := s.want(201, "POST", "/api/v1/hosts/attach", str(at, "attach_token"), body)
	satTok := str(red, "token")
	if str(red, "satellite_id") != sat1 || satTok == "" {
		t.Fatalf("redeem = %v", red)
	}
	if again := s.want(200, "POST", "/api/v1/hosts/attach", str(at, "attach_token"), body); str(again, "token") != satTok {
		t.Fatalf("redeem retry = %v", again)
	}
	s.wantErr(401, "attach_token_used", "POST", "/api/v1/hosts/attach", str(at, "attach_token"), map[string]string{"host": "studio", "os": "linux"})
	// Wrong audience: sat1's token at sat2.
	s2 := call{t, str(obj(m.want(200, "GET", "/api/v1/satellites/"+sat2, alice, nil), "satellite"), "endpoint")}
	s2.wantErr(401, "invalid_attach_token", "POST", "/api/v1/hosts/attach", str(at, "attach_token"), body)

	sh := obj(m.want(200, "GET", "/api/v1/satellites/"+sat1, alice, nil), "satellite")
	if hs := list(sh, "hosts"); len(hs) != 1 || hs[0] != "studio" {
		t.Fatalf("owner show = %v", sh)
	}
	if hv := obj(m.want(200, "GET", "/api/v1/satellites/"+sat1, host, nil), "satellite"); hv["attached"] != true || hv["hosts"] != nil {
		t.Fatalf("host show = %v", hv)
	}
	as := list(m.want(200, "GET", "/api/v1/satellites/assignment?satellite="+sat1, alice, nil), "assignments")
	if len(as) != 1 || str(as[0].(map[string]any), "state") != "attached" {
		t.Fatalf("assignment = %v", as)
	}

	// A second attachment coexists with the first.
	at2 := m.want(201, "POST", "/api/v1/satellites/"+sat2+"/attach", host, nil)
	oldTok2 := str(s2.want(201, "POST", "/api/v1/hosts/attach", str(at2, "attach_token"), body), "token")
	for _, caller := range []string{alice, host} {
		as := list(m.want(200, "GET", "/api/v1/satellites/assignment", caller, nil), "assignments")
		if len(as) != 2 {
			t.Fatalf("concurrent assignments = %v", as)
		}
	}
	for _, id := range []string{sat1, sat2} {
		if hv := obj(m.want(200, "GET", "/api/v1/satellites/"+id, host, nil), "satellite"); hv["attached"] != true {
			t.Fatalf("concurrent host view = %v", hv)
		}
	}

	// Detach via the master revokes the satellite host token.
	m.want(204, "DELETE", "/api/v1/satellites/"+sat1+"/attach", host, nil)
	m.want(204, "DELETE", "/api/v1/satellites/"+sat1+"/attach", host, nil)
	s.wantErr(401, "unauthorized", "DELETE", "/api/v1/hosts/self", satTok, nil)

	if as := list(m.want(200, "GET", "/api/v1/satellites/assignment", host, nil), "assignments"); len(as) != 1 || str(as[0].(map[string]any), "satellite_id") != sat2 || str(as[0].(map[string]any), "state") != "attached" {
		t.Fatalf("surviving assignment = %v", as)
	}
	if again := s2.want(200, "POST", "/api/v1/hosts/attach", str(at2, "attach_token"), body); str(again, "token") != oldTok2 {
		t.Fatalf("other satellite token changed on detach: %v", again)
	}

	// Re-attach to sat2, then leave from the satellite side.
	f.SetSatelliteState(sat2, "stopped")
	m.wantErr(409, "satellite_unavailable", "POST", "/api/v1/satellites/"+sat2+"/attach", host, nil)
	f.SetSatelliteState(sat2, "enabled")
	at2 = m.want(201, "POST", "/api/v1/satellites/"+sat2+"/attach", host, nil)
	tok2 := str(s2.want(201, "POST", "/api/v1/hosts/attach", str(at2, "attach_token"), body), "token")
	if tok2 == oldTok2 {
		t.Fatal("reattach did not refresh the satellite host token")
	}
	s2.wantErr(401, "unauthorized", "DELETE", "/api/v1/hosts/self", oldTok2, nil)
	s2.want(204, "DELETE", "/api/v1/hosts/self", tok2, nil)
	if as := list(m.want(200, "GET", "/api/v1/satellites/assignment", alice, nil), "assignments"); len(as) != 0 {
		t.Fatalf("assignment after leave = %v", as)
	}

	// Expired attach token.
	at3 := m.want(201, "POST", "/api/v1/satellites/"+sat2+"/attach", host, nil)
	later := time.Now().Add(AttachTokenTTL + time.Minute)
	f.SetNow(func() time.Time { return later })
	s2.wantErr(410, "attach_token_expired", "POST", "/api/v1/hosts/attach", str(at3, "attach_token"), body)
	f.SetNow(func() time.Time { return time.Now().UTC() })

	// Unpair: the host token is gone everywhere.
	m.want(204, "DELETE", "/api/v1/hosts/self", host, nil)
	m.wantErr(401, "unauthorized", "DELETE", "/api/v1/hosts/self", host, nil)
	if as := list(m.want(200, "GET", "/api/v1/satellites/assignment", alice, nil), "assignments"); len(as) != 0 {
		t.Fatalf("assignment after unpair = %v", as)
	}
}

func TestErrorEnvelopeOnUnknownRoute(t *testing.T) {
	f := New(t)
	m := call{t, f.URL()}
	m.wantErr(404, "not_found", "GET", "/api/v1/nope", "", nil)
	_, _, hdr := m.do("GET", "/api/v1/nope", "", nil)
	if !strings.HasPrefix(hdr.Get("Content-Type"), "application/json") || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("headers = %v", hdr)
	}
}

func TestHostCircleSharesAndSuiteAccessAreLive(t *testing.T) {
	f := New(t)
	alice, bob := f.AddOwner("alice@example.com"), f.AddOwner("bob@example.com")
	m := call{t, f.URL()}
	hostTok := pairHost(m, alice, "studio")
	// Host tokens are identity-only and cannot administer account shares.
	m.wantErr(403, "insufficient_scope", "GET", "/api/v1/hosts/studio/shares", hostTok, nil)
	invite := obj(m.want(201, "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com", "circle": "team"}), "invitation")
	m.want(200, "POST", "/api/v1/member/invitations/"+str(invite, "id")+"/accept", bob, nil)
	m.want(201, "POST", "/api/v1/hosts/studio/shares", alice, map[string]any{"app": "chat", "circles": []string{"team"}})
	m.wantErr(400, "invalid_share", "POST", "/api/v1/hosts/studio/shares", alice, map[string]string{"app": "chat"})
	m.want(201, "POST", "/api/v1/hosts/studio/shares", alice, map[string]any{"app": "other", "circles": []string{"team"}, "emails": []string{"bob@example.com"}})
	if !f.CanReach("bob@example.com", "studio", "chat") {
		t.Fatal("circle share did not grant")
	}
	mem := list(m.want(200, "GET", "/api/v1/members", alice, nil), "members")[0].(map[string]any)
	m.want(200, "PATCH", "/api/v1/members/"+str(mem, "id"), alice, map[string]string{"circle": "other"})
	if f.CanReach("bob@example.com", "studio", "chat") {
		t.Fatal("circle edit did not revoke live access")
	}
	// Suite CLI and the fake wire share one live state.
	m.want(200, "PUT", "/api/v1/suites/work", alice, map[string]any{"apps": []any{map[string]string{"host": "studio", "app": "chat"}}})
	m.want(201, "POST", "/api/v1/suites/work/shares", alice, map[string]any{"circles": []string{"other"}})
	if !f.CanReach("bob@example.com", "studio", "chat") {
		t.Fatal("suite circle grant did not grant")
	}
	m.want(204, "DELETE", "/api/v1/suites/work/apps/studio/chat", alice, nil)
	if f.CanReach("bob@example.com", "studio", "chat") {
		t.Fatal("suite app removal did not revoke live access")
	}
	m.wantErr(400, "invalid_suite", "PUT", "/api/v1/suites/Bad", alice, map[string]any{"apps": []any{}})
	// Suites are plain owner data: Bob may name Alice's host, but his suite
	// grants nothing there (the host's owner is Alice).
	m.want(200, "PUT", "/api/v1/suites/foreign", bob, map[string]any{"apps": []any{map[string]string{"host": "studio", "app": "chat"}}})
	m.want(201, "POST", "/api/v1/suites/foreign/shares", bob, map[string]any{"circles": []string{"family"}})
	// A logical entry ("*") grants the app on the owner's hosts only.
	m.want(200, "PUT", "/api/v1/suites/any", alice, map[string]any{"apps": []any{map[string]string{"host": "*", "app": "chat"}}})
	m.want(201, "POST", "/api/v1/suites/any/shares", alice, map[string]any{"circles": []string{"other"}})
	if !f.CanReach("bob@example.com", "studio", "chat") {
		t.Fatal("logical suite entry did not grant on the owner's host")
	}
	if f.CanReach("bob@example.com", "studio", "shell") {
		t.Fatal("logical suite entry granted another app")
	}
	hostOnly := f.AddToken("alice@example.com", ScopeHost)
	m.wantErr(403, "insufficient_scope", "GET", "/api/v1/suites", hostOnly, nil)
	memberToken := f.AddToken("alice@example.com", ScopeMembersRead, ScopeMembersWrite)
	m.wantErr(403, "insufficient_scope", "GET", "/api/v1/suites", memberToken, nil)
}

func TestGroupsLifecycleAndMemberConstraints(t *testing.T) {
	f := New(t)
	alice, bob := f.AddOwner("alice@example.com"), f.AddOwner("bob@example.com")
	m := call{t, f.URL()}
	pairHost(m, alice, "studio")

	// Alice invites bob, bob accepts -> active mutual member
	invite := obj(m.want(201, "POST", "/api/v1/members", alice, map[string]string{"email": "bob@example.com", "circle": "team"}), "invitation")
	m.want(200, "POST", "/api/v1/member/invitations/"+str(invite, "id")+"/accept", bob, nil)

	// Non-member refused: 400 not_a_member
	m.wantErr(400, "not_a_member", "POST", "/api/v1/groups/devs/members", alice, map[string]any{"emails": []string{"stranger@example.com"}})

	// Owner allowed in group
	res := m.want(200, "POST", "/api/v1/groups/devs/members", alice, map[string]any{"emails": []string{"alice@example.com"}})
	groups := list(res, "groups")
	if len(groups) != 1 || str(groups[0].(map[string]any), "name") != "devs" {
		t.Fatalf("unexpected add group response: %v", res)
	}

	// Active member allowed in group
	m.want(200, "POST", "/api/v1/groups/devs/members", alice, map[string]any{"emails": []string{"bob@example.com"}})

	// List groups
	allGroups := list(m.want(200, "GET", "/api/v1/groups", alice, nil), "groups")
	if len(allGroups) != 1 {
		t.Fatalf("expected 1 group, got %d", len(allGroups))
	}
	devsMembers := list(allGroups[0].(map[string]any), "members")
	if len(devsMembers) != 2 {
		t.Fatalf("expected 2 members in devs, got %d", len(devsMembers))
	}

	// Filter by name
	filtered := list(m.want(200, "GET", "/api/v1/groups?name=devs", alice, nil), "groups")
	if len(filtered) != 1 {
		t.Fatalf("expected 1 group matching devs, got %d", len(filtered))
	}
	emptyFilter := list(m.want(200, "GET", "/api/v1/groups?name=nonexistent", alice, nil), "groups")
	if len(emptyFilter) != 0 {
		t.Fatalf("expected 0 groups matching nonexistent, got %d", len(emptyFilter))
	}

	// Remove member from group
	m.want(204, "DELETE", "/api/v1/groups/devs/members/bob@example.com", alice, nil)
	filtered = list(m.want(200, "GET", "/api/v1/groups?name=devs", alice, nil), "groups")
	devsMembers = list(filtered[0].(map[string]any), "members")
	if len(devsMembers) != 1 || devsMembers[0].(string) != "alice@example.com" {
		t.Fatalf("expected only alice in devs, got %v", devsMembers)
	}

	// Add bob back, then remove bob's member row -> drops group row
	m.want(200, "POST", "/api/v1/groups/devs/members", alice, map[string]any{"emails": []string{"bob@example.com"}})
	memID := str(list(m.want(200, "GET", "/api/v1/members", alice, nil), "members")[0].(map[string]any), "id")
	m.want(204, "DELETE", "/api/v1/members/"+memID, alice, nil)

	filtered = list(m.want(200, "GET", "/api/v1/groups?name=devs", alice, nil), "groups")
	devsMembers = list(filtered[0].(map[string]any), "members")
	if len(devsMembers) != 1 || devsMembers[0].(string) != "alice@example.com" {
		t.Fatalf("expected removing member to drop group rows, got %v", devsMembers)
	}

	// Create share naming group "devs"
	shr := obj(m.want(201, "POST", "/api/v1/hosts/studio/shares", alice, map[string]any{
		"app":     "chat",
		"circles": []string{},
		"groups":  []string{"devs"},
		"emails":  []string{},
	}), "share")
	if len(list(shr, "groups")) != 1 {
		t.Fatalf("share groups: %v", shr)
	}

	// Delete group "devs" -> removes group from every grant that names it
	m.want(204, "DELETE", "/api/v1/groups/devs", alice, nil)
	shares := list(m.want(200, "GET", "/api/v1/hosts/studio/shares", alice, nil), "shares")
	if len(shares) != 1 {
		t.Fatalf("expected 1 share, got %d", len(shares))
	}
	shrGroups := list(shares[0].(map[string]any), "groups")
	if len(shrGroups) != 0 {
		t.Fatalf("expected group removed from share, got %v", shrGroups)
	}
}

func TestWhoAdmittedRules(t *testing.T) {
	f := New(t)
	alice := f.AddOwner("alice@example.com")
	bob := f.AddOwner("bob@example.com")
	carol := f.AddOwner("carol@example.com")
	dave := f.AddOwner("dave@example.com")
	eve := f.AddOwner("eve@example.com")
	m := call{t, f.URL()}
	pairHost(m, alice, "studio")

	makeMutual := func(ownerTok, memberTok, email, circle string) {
		inv := obj(m.want(201, "POST", "/api/v1/members", ownerTok, map[string]string{"email": email, "circle": circle}), "invitation")
		m.want(200, "POST", "/api/v1/member/invitations/"+str(inv, "id")+"/accept", memberTok, nil)
	}

	makeMutual(alice, bob, "bob@example.com", "team")
	makeMutual(alice, carol, "carol@example.com", "team")
	makeMutual(alice, dave, "dave@example.com", "guest")
	makeMutual(alice, eve, "eve@example.com", "guest")

	// Create groups
	m.want(200, "POST", "/api/v1/groups/alpha/members", alice, map[string]any{"emails": []string{"bob@example.com", "dave@example.com"}})
	m.want(200, "POST", "/api/v1/groups/beta/members", alice, map[string]any{"emails": []string{"carol@example.com"}})

	// Rule 1: Empty list of rules -> owner only (who returns empty list of non-owner emails)
	whoEmpty := m.want(200, "GET", "/api/v1/hosts/studio/apps/none/who", alice, nil)
	if str(whoEmpty, "owner") != "alice@example.com" || len(list(whoEmpty, "emails")) != 0 {
		t.Fatalf("empty rules who: %v", whoEmpty)
	}

	// Rule 2: Circle rule -> circles: ["team"]
	m.want(201, "POST", "/api/v1/hosts/studio/shares", alice, map[string]any{
		"app":     "circle-app",
		"circles": []string{"team"},
		"groups":  []string{},
		"emails":  []string{},
	})
	whoCircle := m.want(200, "GET", "/api/v1/hosts/studio/apps/circle-app/who", alice, nil)
	emailsCircle := list(whoCircle, "emails")
	if len(emailsCircle) != 2 || emailsCircle[0].(string) != "bob@example.com" || emailsCircle[1].(string) != "carol@example.com" {
		t.Fatalf("circle rule who: got %v, want bob, carol", emailsCircle)
	}

	// Rule 3: Circle + group rule -> circles: ["team"], groups: ["alpha"]
	// Bob is team + alpha -> matches.
	// Carol is team + beta (not alpha) -> no.
	// Dave is alpha, but guest (not team) -> no.
	m.want(201, "POST", "/api/v1/hosts/studio/shares", alice, map[string]any{
		"app":     "cg-app",
		"circles": []string{"team"},
		"groups":  []string{"alpha"},
		"emails":  []string{},
	})
	whoCG := m.want(200, "GET", "/api/v1/hosts/studio/apps/cg-app/who", alice, nil)
	emailsCG := list(whoCG, "emails")
	if len(emailsCG) != 1 || emailsCG[0].(string) != "bob@example.com" {
		t.Fatalf("circle+group rule who: got %v, want [bob@example.com]", emailsCG)
	}

	// Rule 4: Email rule -> emails: ["dave@example.com"]
	m.want(201, "POST", "/api/v1/hosts/studio/shares", alice, map[string]any{
		"app":     "email-app",
		"circles": []string{},
		"groups":  []string{},
		"emails":  []string{"dave@example.com"},
	})
	whoEmail := m.want(200, "GET", "/api/v1/hosts/studio/apps/email-app/who", alice, nil)
	emailsEmail := list(whoEmail, "emails")
	if len(emailsEmail) != 1 || emailsEmail[0].(string) != "dave@example.com" {
		t.Fatalf("email rule who: got %v, want [dave@example.com]", emailsEmail)
	}

	// Caller must be host owner
	m.wantErr(403, "not_owner", "GET", "/api/v1/hosts/studio/apps/circle-app/who", bob, nil)
}

func TestMultiplePendingAttachmentsAndUnpair(t *testing.T) {
	f := New(t)
	owner := f.AddOwner("owner@example.com")
	m := call{t, f.URL()}
	host := pairHost(m, owner, "studio")
	other := pairHost(m, owner, "other")
	type attachment struct {
		id, token string
		satellite call
	}
	var attachments []attachment
	for _, name := range []string{"lab", "zoo"} {
		id := f.AddSatellite(t, "owner@example.com", name)
		at := m.want(201, "POST", "/api/v1/satellites/"+id+"/attach", host, nil)
		attachments = append(attachments, attachment{id, str(at, "attach_token"), call{t, str(obj(at, "satellite"), "endpoint")}})
	}
	// Refreshing one pending pair must not invalidate the other pair's token.
	first := &attachments[0]
	old := first.token
	at := m.want(201, "POST", "/api/v1/satellites/"+first.id+"/attach", host, nil)
	first.token = str(at, "attach_token")
	body := map[string]string{"host": "studio"}
	first.satellite.wantErr(401, "invalid_attach_token", "POST", "/api/v1/hosts/attach", old, body)
	for i := range attachments {
		a := &attachments[i]
		a.token = str(a.satellite.want(201, "POST", "/api/v1/hosts/attach", a.token, body), "token")
	}
	if rows := list(m.want(200, "GET", "/api/v1/satellites/assignment", other, nil), "assignments"); len(rows) != 0 {
		t.Fatalf("another host sees assignments: %v", rows)
	}
	m.want(204, "DELETE", "/api/v1/hosts/self", host, nil)
	if rows := list(m.want(200, "GET", "/api/v1/satellites/assignment", owner, nil), "assignments"); len(rows) != 0 {
		t.Fatalf("unpair left assignments: %v", rows)
	}
	for _, a := range attachments {
		a.satellite.wantErr(401, "unauthorized", "DELETE", "/api/v1/hosts/self", a.token, nil)
		view := obj(m.want(200, "GET", "/api/v1/satellites/"+a.id, owner, nil), "satellite")
		if hosts := list(view, "hosts"); len(hosts) != 0 {
			t.Fatalf("unpair left satellite hosts: %v", hosts)
		}
	}
}

func TestSatelliteTokenExchangeAndMountedApp(t *testing.T) {
	f := New(t)
	now := time.Date(2026, 11, 24, 23, 0, 0, 0, time.UTC)
	f.SetNow(func() time.Time { return now })

	owner := f.AddOwner("owner@example.com")
	member := f.AddOwner("member@example.com")
	stranger := f.AddOwner("stranger@example.com")
	readOnly := f.AddToken("member@example.com", ScopeMembersRead)

	m := call{t, f.URL()}
	hostTok := pairHost(m, owner, "studio")
	satID := f.AddSatellite(t, "owner@example.com", "zoo")
	sat := call{t, f.SatelliteURL(satID)}

	// Mutual membership for member@example.com.
	inv := obj(m.want(201, "POST", "/api/v1/members", owner, map[string]string{"email": "member@example.com", "circle": "team"}), "invitation")
	m.want(200, "POST", "/api/v1/member/invitations/"+str(inv, "id")+"/accept", member, map[string]string{"circle": "team"})

	const exchange = "/api/v1/tokens/exchange"
	request := map[string]any{"scopes": []string{ScopeHostProxy}}
	admit := "/api/v1/satellites/" + satID + "/admit"
	setRules := func(rules ...AdmitRule) {
		m.want(200, "PUT", admit, owner, map[string]any{"rules": rules})
	}
	setRules(AdmitRule{Circles: []string{"team"}})
	other := f.AddSatellite(t, "owner@example.com", "other")
	f.RecordSatelliteLogin(other, "member@example.com")
	if got := sat.want(403, "POST", exchange, member, request)["error"]; got != "delegation refused" {
		t.Fatalf("admitted without a login grant: %v", got)
	}
	f.RecordSatelliteLogin(satID, "member@example.com")
	setRules(AdmitRule{Circles: []string{"family"}})
	if got := sat.want(403, "POST", exchange, member, request)["error"]; got != "delegation refused" {
		t.Fatalf("previous login without current admission: %v", got)
	}
	setRules(AdmitRule{Circles: []string{"team"}})
	narrow := f.AddToken("member@example.com", ScopeSatellitesDelegate, ScopeHostProxy)
	if got := sat.want(403, "POST", exchange, narrow, map[string]any{"scopes": []string{ScopeHostProxy, "ssh:read"}})["error"]; got != "scope escalation refused" {
		t.Fatalf("additional unheld scope: %v", got)
	}
	cutoff := now.Add(23 * time.Second)
	f.mu.Lock()
	f.tokens[narrow].expires = cutoff
	f.mu.Unlock()
	if got := sat.want(201, "POST", exchange, narrow, request)["expires_at"]; got != cutoff.Format(time.RFC3339) {
		t.Fatalf("expiry = %v, want account cutoff %s", got, cutoff)
	}
	sat.want(201, "POST", exchange, owner, request)

	// Refusals: missing token, narrow token, host token, non-member, invalid TTL (>1h), owner-only scope by member.
	sat.wantErr(401, "unauthorized", "POST", "/api/v1/tokens/exchange", "", map[string]any{"scopes": []string{"host:proxy"}})
	sat.wantErr(403, "insufficient_scope", "POST", "/api/v1/tokens/exchange", readOnly, map[string]any{"scopes": []string{"host:proxy"}})
	sat.wantErr(403, "insufficient_scope", "POST", "/api/v1/tokens/exchange", hostTok, map[string]any{"scopes": []string{"host:proxy"}})
	sat.wantErr(403, "exchange_refused", "POST", "/api/v1/tokens/exchange", stranger, map[string]any{"scopes": []string{"host:proxy"}})
	sat.wantErr(400, "invalid_ttl", "POST", "/api/v1/tokens/exchange", member, map[string]any{"scopes": []string{"host:proxy"}, "ttl": "2h"})
	sat.wantErr(403, "insufficient_scope", "POST", "/api/v1/tokens/exchange", member, map[string]any{"scopes": []string{"host:invite-mint"}})

	// Default TTL is 30m; explicit 10m is honored.
	defEx := sat.want(201, "POST", "/api/v1/tokens/exchange", member, map[string]any{"scopes": []string{"host:proxy"}})
	if str(defEx, "expires_at") != now.Add(30*time.Minute).Format(time.RFC3339) {
		t.Fatalf("default ttl expires_at = %q", str(defEx, "expires_at"))
	}
	shortEx := sat.want(201, "POST", "/api/v1/tokens/exchange", member, map[string]any{"scopes": []string{"host:proxy"}, "ttl": "10m"})
	xtok := str(shortEx, "token")
	if xtok == "" || str(shortEx, "expires_at") != now.Add(10*time.Minute).Format(time.RFC3339) {
		t.Fatal("missing exchanged token or incorrect expiry")
	}
	// An exchanged satellite token cannot re-exchange itself.
	sat.wantErr(403, "insufficient_scope", "POST", "/api/v1/tokens/exchange", xtok, map[string]any{"scopes": []string{"host:proxy"}})

	var forwardedUser, forwardedPrefix, forwardedPath, forwardedStamp string
	f.MountApp(satID, "studio", "site", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwardedUser = r.Header.Get("X-Periscope-User")
		forwardedPrefix = r.Header.Get("X-Forwarded-Prefix")
		forwardedPath = r.URL.Path
		forwardedStamp = r.Header.Get("X-Periscope-Serving")
		writeJSON(w, 200, map[string]any{"ok": true})
	}))

	// Unshared app refuses with 403 not_shared.
	sat.wantErr(403, "not_shared", "POST", "/matrix/h/studio/app/site/mcp", xtok, nil)

	// Owner shares studio/site with circle team -> member reaches app with X-Periscope-User stamped.
	m.want(201, "POST", "/api/v1/hosts/studio/shares", owner, map[string]any{"app": "site", "circles": []string{"team"}})
	sat.want(200, "POST", "/matrix/h/studio/app/site/mcp", xtok, nil,
		"Idempotency-Key", "call", "X-Periscope-Serving", "profile-variant")
	if forwardedUser != "member@example.com" || forwardedPrefix != "/matrix/h/studio/app/site" || forwardedPath != "/mcp" {
		t.Fatalf("forwarded = user=%q prefix=%q path=%q", forwardedUser, forwardedPrefix, forwardedPath)
	}
	if forwardedStamp != "" {
		t.Fatal("public proxy forwarded a caller-supplied serving stamp")
	}

	// Past TTL, old exchanged token is rejected with 401 unauthorized.
	now = now.Add(11 * time.Minute)
	sat.want(401, "POST", "/matrix/h/studio/app/site/mcp", xtok, nil, "Idempotency-Key", "call")
}

func TestChildTokenMintAttenuation(t *testing.T) {
	f := New(t)
	now := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	f.SetNow(func() time.Time { return now })
	parent := f.AddOwner("owner@example.com")
	c := call{t, f.URL()}
	body := map[string]any{"name": "mcp-connect-test", "scopes": []string{ScopeSatellitesDelegate, ScopeHostProxy}, "ttl": "1h"}
	status, minted, _ := c.do("POST", "/api/v1/tokens", parent, body)
	if status != http.StatusCreated {
		t.Fatalf("mint status = %d", status)
	}
	child := minted["token"].(string)
	f.mu.Lock()
	tok := f.tokens[child]
	if child == parent || len(tok.scopes) != 2 || !hasScope(tok, ScopeSatellitesDelegate) || !hasScope(tok, ScopeHostProxy) || tok.email != "owner@example.com" || !tok.expires.Equal(now.Add(time.Hour)) {
		t.Error("child identity, exact attenuation or expiry incorrect")
	}
	f.mu.Unlock()
	// Assert at the satellite fake that the exchange carries only the child.
	sat := f.AddSatellite(t, "owner@example.com", "test")
	s := call{t, f.SatelliteURL(sat)}
	status, _, _ = s.do("POST", "/api/v1/tokens/exchange", child, map[string]any{"scopes": []string{ScopeHostProxy}, "ttl": "10m"})
	if status != 201 {
		t.Fatalf("child exchange status = %d", status)
	}
	for _, scopes := range [][]string{{ScopeHostProxy}, {ScopeSatellitesDelegate}, {"other:read"}} {
		limited := f.AddToken("owner@example.com", scopes...)
		status, _, _ = c.do("POST", "/api/v1/tokens", limited, body)
		if status != 403 {
			t.Fatalf("unheld scope mint status = %d", status)
		}
	}
	f.SetNow(func() time.Time { return now.Add(time.Hour) })
	status, _, _ = s.do("POST", "/api/v1/tokens/exchange", child, map[string]any{"scopes": []string{ScopeHostProxy}, "ttl": "10m"})
	if status != 401 {
		t.Fatalf("expired child exchange status = %d", status)
	}
}
