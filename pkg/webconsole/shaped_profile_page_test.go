package webconsole

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/qiangli/yoke/pkg/social/profilepage"
)

func TestProfileVariantOwnerMount(t *testing.T) {
	const app, profile, circle, host = "repair", "example", "region", "owner-host"
	const prefix = "/matrix/h/" + host + "/app/" + app
	writeOutpostConfig(t, map[string]any{
		"apps": []map[string]any{{"name": app, "enabled": true, "trust_cloud_identity": true,
			"profile_variants": true, "sso_secret": synthSSOSecret}},
	}, 0o600)
	home := t.TempDir()
	h := newTestHandler(t, Options{
		RequireLogin: true, Shape: ShapeOptions{Home: home},
		Panels: []Panel{{Name: app, Path: "/" + app + "/", Available: true, Auth: AuthSystem,
			Source: "registered", ShapedSource: t.TempDir(), Shaping: &fleet.AppShaping{
				ProfilePage: &fleet.ProfilePageBinding{ProfileID: profile, Circle: circle, Owner: "owner"},
			}}},
	})
	revision, candidate := strings.Repeat("a", 40), strings.Repeat("b", 40)
	selected := social.Card{DisplayName: "Approved regional card"}
	document, err := profilepage.Render([]byte("{}"), selected, revision)
	if err != nil {
		t.Fatal(err)
	}
	ref := social.ArtifactRef{Host: host, App: app, Revision: revision, Digest: profilepage.Digest(document)}
	record, err := json.Marshal(map[string]any{
		"host": host, "transition": social.VariantTransition{ProfileID: profile, Circle: circle, Card: selected,
			Desired: &social.Variant{Current: ref}},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "src", ".profile-pages", app)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string][]byte{
		revision + ".json":  record,
		revision + ".html":  document,
		candidate + ".html": []byte("unapproved candidate"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), contents, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, route string, raw []byte, reference, request, stamp string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/"+app+route, bytes.NewReader(raw))
		r.RemoteAddr = loPeer
		r.Header.Set("X-Forwarded-Prefix", prefix)
		if stamp != "" {
			r.Header.Set(profilepage.ServingHeader, profilepage.ServingStamp)
		}
		if stamp == "signed" {
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			mac := hmac.New(sha256.New, []byte(synthSSOSecret))
			_, _ = mac.Write([]byte(profilepage.ServingStamp + "\n" + method + "\n" + r.URL.Path + "\n" + prefix + "\n" + ts))
			r.Header.Set("X-Outpost-Identity-Ts", ts)
			r.Header.Set("X-Outpost-Identity-Sig", hex.EncodeToString(mac.Sum(nil)))
		}
		if reference != "" {
			r.Header.Set(profilepage.ReadHeader, reference)
			r.Header.Set(profilepage.RequestHeader, request)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const request = "one-serving-request"
	issue := func(rev, aud, digest, stamp string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(profilepage.ReadRequest{Revision: rev, Circle: aud, Digest: digest, Request: request})
		return call(http.MethodPost, profilepage.ReadPath, raw, "", "", stamp)
	}
	for _, tc := range []struct{ rev, circle, digest, stamp string }{
		{revision, circle, ref.Digest, ""},
		{revision, circle, ref.Digest, "forged"},
		{candidate, circle, profilepage.Digest([]byte("unapproved candidate")), "signed"},
		{revision, "private", ref.Digest, "signed"},
		{revision, circle, profilepage.Digest([]byte("different")), "signed"},
	} {
		w := issue(tc.rev, tc.circle, tc.digest, tc.stamp)
		if w.Code == 200 || strings.Contains(w.Body.String(), "reference") {
			t.Fatalf("unauthorized issue returned %d", w.Code)
		}
	}
	raw := []byte(`{"revision":"` + revision + `","circle":"region","digest":"` + ref.Digest + `","request":"one-serving-request","profile_id":"example"}`)
	if w := call(http.MethodPost, profilepage.ReadPath, raw, "", "", "signed"); w.Code == 200 {
		t.Fatal("issue accepted the obsolete profile_id field")
	}

	w := issue(revision, circle, ref.Digest, "signed")
	var grant profilepage.ReadResponse
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &grant) != nil || grant.ExpiresIn <= 0 ||
		grant.Reference == "" || len(grant.Reference) > 1024 || w.Header().Get(profilepage.ReadHeader) != "" {
		t.Fatalf("unexpected grant response status %d", w.Code)
	}
	get := func(request, stamp string) *httptest.ResponseRecorder {
		return call(http.MethodGet, profilepage.ObjectPath, nil, grant.Reference, request, stamp)
	}
	for _, denied := range []*httptest.ResponseRecorder{get(request, ""), get("wrong", "signed")} {
		if denied.Code == 200 || strings.Contains(denied.Body.String(), grant.Reference) {
			t.Fatal("denied request exposed the read reference")
		}
	}
	if got := get(request, "signed"); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), document) {
		t.Fatalf("approved object returned %d", got.Code)
	}
	if got := get(request, "signed"); got.Code == 200 {
		t.Fatal("read token was accepted twice")
	}
	w = issue(revision, circle, ref.Digest, "signed")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &grant) != nil {
		t.Fatalf("second issuance returned %d", w.Code)
	}
	if err := os.WriteFile(filepath.Join(dir, revision+".html"), []byte("corrupted artifact"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := get(request, "signed"); got.Code == 200 || strings.Contains(got.Body.String(), "corrupted artifact") {
		t.Fatal("redemption served corrupted bytes")
	}
}
