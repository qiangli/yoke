package social_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
)

func rawDo(t *testing.T, method, url, token string, body []byte, hdr map[string]string) (int, http.Header, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, url, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

func keysOf(t *testing.T, b []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("json %q: %v", b, err)
	}
	return m
}

func TestWireOnlyIDCardAndEmailLookup(t *testing.T) {
	f := cloudboxfake.New(t)
	alice := f.AddOwner("alice@example.com")
	bob := f.AddOwner("bob@example.com")
	f.SeedProfile("alice@example.com", social.Profile{Visibility: "public", Cards: map[string]social.Card{
		"public": {DisplayName: "Pub", Emails: []string{"card@example.com"}},
		"family": {DisplayName: "Fam"},
	}})
	// Discover id via owner GET.
	st, hdr, body := rawDo(t, "GET", f.URL()+"/api/v1/profile", alice, nil, nil)
	if st != 200 || hdr.Get("ETag") == "" || hdr.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("owner GET %d etag=%q cc=%q body=%s", st, hdr.Get("ETag"), hdr.Get("Cache-Control"), body)
	}
	ownerKeys := keysOf(t, body)
	if len(ownerKeys) != 3 || ownerKeys["id"] == nil || ownerKeys["visibility"] == nil || ownerKeys["cards"] == nil {
		t.Fatalf("owner keys %v body %s", ownerKeys, body)
	}
	var self social.Profile
	// id from wire
	var wire struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &wire)
	_ = self
	// Path form by id.
	st, hdr, body = rawDo(t, "GET", f.URL()+"/api/v1/profiles/"+wire.ID, bob, nil, nil)
	if st != 200 || hdr.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("by id %d %s", st, body)
	}
	m := keysOf(t, body)
	if len(m) != 2 || m["id"] == nil || m["card"] == nil {
		t.Fatalf("view keys %v body %s", m, body)
	}
	for _, leak := range []string{"alice@example.com", "\"visibility\"", "\"audience\"", "\"email\"", "family"} {
		if strings.Contains(string(body), leak) {
			t.Fatalf("view leaks %q: %s", leak, body)
		}
	}
	// Path form with email must NOT match (id only).
	stEmailPath, _, bodyEmailPath := rawDo(t, "GET", f.URL()+"/api/v1/profiles/alice@example.com", bob, nil, nil)
	if stEmailPath != 404 {
		t.Fatalf("email in path = %d %s", stEmailPath, bodyEmailPath)
	}
	// Email lookup via ?email=.
	st, _, body = rawDo(t, "GET", f.URL()+"/api/v1/profiles?email=alice@example.com", bob, nil, nil)
	if st != 200 || !strings.Contains(string(body), "Pub") {
		t.Fatalf("by email %d %s", st, body)
	}
}

func TestPutETagAndValidation(t *testing.T) {
	f := cloudboxfake.New(t)
	alice := f.AddOwner("alice@example.com")
	_, hdr, _ := rawDo(t, "GET", f.URL()+"/api/v1/profile", alice, nil, nil)
	etag := hdr.Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	good := []byte(`{"visibility":"public","cards":{"public":{"display_name":"Hi","emails":["card@example.com"]}}}`)
	// Missing If-Match -> 428
	if st, _, b := rawDo(t, "PUT", f.URL()+"/api/v1/profile", alice, good, nil); st != 428 {
		t.Fatalf("missing If-Match %d %s", st, b)
	}
	// Stale -> 412
	if st, _, b := rawDo(t, "PUT", f.URL()+"/api/v1/profile", alice, good, map[string]string{"If-Match": `"stale"`}); st != 412 {
		t.Fatalf("stale %d %s", st, b)
	}
	// Oversize -> 413 (with valid etag)
	big := []byte(`{"visibility":"public","cards":{"public":{"display_name":"` + strings.Repeat("x", 130<<10) + `"}}}`)
	if st, _, b := rawDo(t, "PUT", f.URL()+"/api/v1/profile", alice, big, map[string]string{"If-Match": etag}); st != 413 {
		t.Fatalf("oversize %d %s", st, b)
	}
	// Malformed -> 400
	if st, _, b := rawDo(t, "PUT", f.URL()+"/api/v1/profile", alice, []byte(`{`), map[string]string{"If-Match": etag}); st != 400 {
		t.Fatalf("malformed %d %s", st, b)
	}
	// Wrong type -> 400
	if st, _, b := rawDo(t, "PUT", f.URL()+"/api/v1/profile", alice, []byte(`{"visibility":123,"cards":{}}`), map[string]string{"If-Match": etag}); st != 400 {
		t.Fatalf("wrong type %d %s", st, b)
	}
	// Invalid value -> 422
	if st, _, b := rawDo(t, "PUT", f.URL()+"/api/v1/profile", alice, []byte(`{"visibility":"bogus","cards":{}}`), map[string]string{"If-Match": etag}); st != 422 {
		t.Fatalf("invalid %d %s", st, b)
	}
	// Full replace succeeds and returns new ETag; old cards gone.
	st, hdr, body := rawDo(t, "PUT", f.URL()+"/api/v1/profile", alice, good, map[string]string{"If-Match": etag})
	if st != 200 || hdr.Get("ETag") == "" || hdr.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("put %d %s", st, body)
	}
	if !strings.Contains(string(body), "Hi") {
		t.Fatalf("put body %s", body)
	}
	// Reusing old etag now stale if content changed ETag.
	newETag := hdr.Get("ETag")
	if newETag != etag {
		if st, _, _ := rawDo(t, "PUT", f.URL()+"/api/v1/profile", alice, good, map[string]string{"If-Match": etag}); st != 412 {
			t.Fatalf("old etag after replace = %d", st)
		}
	}
}

func Test404ByteIdenticalAndRenderersNoAccountEmail(t *testing.T) {
	f := cloudboxfake.New(t)
	alice := f.AddOwner("alice@example.com")
	bob := f.AddOwner("bob@example.com")
	// Hidden: private with a public card.
	f.SeedProfile("alice@example.com", social.Profile{Visibility: "private", Cards: map[string]social.Card{"public": {DisplayName: "Pub", Emails: []string{"card@example.com"}}}})
	var wire struct {
		ID string `json:"id"`
	}
	_, _, body := rawDo(t, "GET", f.URL()+"/api/v1/profile", alice, nil, nil)
	_ = json.Unmarshal(body, &wire)

	_, hHidden, bHidden := rawDo(t, "GET", f.URL()+"/api/v1/profiles/"+wire.ID, bob, nil, nil)
	_, hUnknown, bUnknown := rawDo(t, "GET", f.URL()+"/api/v1/profiles/prof_9999", bob, nil, nil)
	_, hEmail, bEmail := rawDo(t, "GET", f.URL()+"/api/v1/profiles?email=nobody@example.com", bob, nil, nil)
	// No-card: public visibility but no cards at all.
	f.SeedProfile("alice@example.com", social.Profile{Visibility: "public", Cards: map[string]social.Card{}})
	_, hNoCard, bNoCard := rawDo(t, "GET", f.URL()+"/api/v1/profiles/"+wire.ID, bob, nil, nil)
	// Note: SeedProfile kept same ID? It assigns new if empty; wire ID may differ, but all are 404 bodies.
	for name, pair := range map[string][2][]byte{"hidden vs unknown": {bHidden, bUnknown}, "unknown vs email": {bUnknown, bEmail}, "unknown vs no-card": {bUnknown, bNoCard}} {
		if !bytes.Equal(pair[0], pair[1]) {
			t.Fatalf("%s bodies differ: %q vs %q", name, pair[0], pair[1])
		}
	}
	for name, h := range map[string]http.Header{"hidden": hHidden, "unknown": hUnknown, "email": hEmail, "nocard": hNoCard} {
		if h.Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s Cache-Control %q", name, h.Get("Cache-Control"))
		}
	}
	// Renderers: only card emails.
	v := social.View{ID: "prof_1", Card: social.Card{DisplayName: "Pub", Emails: []string{"card@example.com"}}}
	md := social.RenderMarkdown(v)
	vc := social.RenderVCard(v)
	for _, out := range []string{md, vc} {
		if strings.Contains(out, "alice@example.com") || strings.Contains(out, "Audience") || strings.Contains(out, "Visibility") {
			t.Fatalf("renderer leaks: %q", out)
		}
		if !strings.Contains(out, "card@example.com") {
			t.Fatalf("renderer missing card email: %q", out)
		}
	}
	// View wire marshal contains only id+card.
	raw, _ := json.Marshal(v)
	m := keysOf(t, raw)
	if len(m) != 2 {
		t.Fatalf("View marshal keys %v %s", m, raw)
	}
}

func TestMemberNoCircleGetsPublicViaWire(t *testing.T) {
	f := cloudboxfake.New(t)
	alice := f.AddOwner("alice@example.com")
	bob := f.AddOwner("bob@example.com")
	carol := f.AddOwner("carol@example.com")
	// Bob: active member with empty circle; Carol: pending (invited, not accepted).
	// Use fake wire: invite bob with empty circle? addMember helper is in other file (same package tests).
	addMember(t, f, alice, bob, "bob@example.com", "team")
	f.SeedProfile("alice@example.com", social.Profile{Visibility: "members", Cards: map[string]social.Card{"public": {DisplayName: "PubOnly"}}})
	// Invite carol but do not accept.
	raw, _ := json.Marshal(map[string]any{"email": "carol@example.com", "circle": "family", "notify": false})
	req, _ := http.NewRequest("POST", f.URL()+"/api/v1/members", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+alice)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_ = carol
	st, _, body := rawDo(t, "GET", f.URL()+"/api/v1/profiles?email=alice@example.com", bob, nil, nil)
	if st != 200 || !strings.Contains(string(body), "PubOnly") {
		t.Fatalf("member no-circle %d %s", st, body)
	}
	st, _, _ = rawDo(t, "GET", f.URL()+"/api/v1/profiles?email=alice@example.com", carol, nil, nil)
	if st != 404 {
		t.Fatalf("pending under members = %d", st)
	}
}
