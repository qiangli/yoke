// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/coopauth"
)

func TestMountedShapePreview(t *testing.T) {
	const (
		app      = "site"
		id       = "0123456789abcdef"
		secret   = "test-app-sso-key"
		external = "/matrix/h/example/app/site"
		preview  = "/site/.shape/preview/" + id
		peer     = "127.0.0.1:4100"
	)
	home := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if err := os.MkdirAll(filepath.Join(xdg, "matrix"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The app has its own signing key, distinct from the console mount's.
	config := trustFile{ServiceSSO: map[string]string{"apps": "test-console-sso-key"}}
	if err := json.Unmarshal([]byte(`[{"name":"site","enabled":true,"trust_cloud_identity":true,"sso_secret":"`+secret+`"}]`), &config.Apps); err != nil {
		t.Fatal(err)
	}
	// trustFile's remaining fields are shared with the loader and its JSON tags.
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "matrix", "agent.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	source, base := newManagedScopedApp(t, home, app, `{"scopes":{
		"shape":{"circles":["company"],"groups":["design"]},
		"edit":{"circles":["company"],"groups":["support"]}
	}}`)
	owner := HostOwnerPrincipal()
	panel := Panel{Name: app, Path: "/site/", ShapedSource: source, Available: true, Auth: AuthSystem, Source: "registered"}
	opts := Options{Panels: []Panel{panel}, Shape: ShapeOptions{Home: home, Owner: owner}}
	s := &server{opts: opts}
	consoleCandidate(t, s.shapedApp(panel), owner, id, base, func(work string) {
		for file, body := range map[string]string{
			"index.html": "<!doctype html><h1>Candidate page</h1>",
			"page.json":  `{"title":"Candidate JSON"}`,
		} {
			if err := os.WriteFile(filepath.Join(work, "public", file), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
	h := newTestHandler(t, opts)
	ownerHeaders := signedMemberHeaders(secret, external, "owner", "", "", "owner@example.test")
	memberHeaders := signedMemberHeaders(secret, external, "member", "company", "design", "member@example.test")
	editHeaders := signedMemberHeaders(secret, "/app/site", "member", "company", "support", "editor@example.test")
	for _, tc := range []struct {
		name    string
		headers http.Header
	}{
		{"owner", ownerHeaders},
		{"shape member", memberHeaders},
		{"edit member", editHeaders},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, page := range []struct {
				path, contentType, body string
			}{
				{"/", "text/html", "Candidate page"},
				{"/page.json", "application/json", `{"title":"Candidate JSON"}`},
			} {
				got := do(h, http.MethodGet, preview+page.path, peer, tc.headers)
				if got.Code != http.StatusOK || !strings.HasPrefix(got.Header().Get("Content-Type"), page.contentType) || !strings.Contains(got.Body.String(), page.body) {
					t.Errorf("%s: status %d, headers %v, body %s", page.path, got.Code, got.Header(), got.Body)
				}
			}
		})
	}
	wantLocation := external + "/.shape/preview/" + id + "/"
	if got := do(h, http.MethodGet, preview, peer, memberHeaders); got.Code != http.StatusFound || got.Header().Get("Location") != wantLocation {
		t.Errorf("preview redirect = %d %q, want 302 %q", got.Code, got.Header().Get("Location"), wantLocation)
	}
	forged := memberHeaders.Clone()
	forged.Del(coopauth.HdrRelationshipSig)
	for _, tc := range []struct {
		name       string
		headers    http.Header
		cause, fix string
	}{
		{"outsider", signedMemberHeaders(secret, external, "account", "", "", ""), "requires the owner", "bashy shape scope set edit"},
		{"unscoped member", signedMemberHeaders(secret, external, "member", "company", "other", "other@example.test"), "requires the owner", "bashy shape scope set edit"},
		{"unsigned relationship", forged, "requires a signed app session", "curl -b"},
		{"anonymous", http.Header{coopauth.HdrForwardedPrefix: {external}}, "requires a signed app session", "curl -b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, suffix := range []string{"/", "/page.json"} {
				got := do(h, http.MethodGet, preview+suffix, peer, tc.headers)
				if got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), tc.cause) || !strings.Contains(got.Body.String(), tc.fix) {
					t.Errorf("%s: status %d, body %s", suffix, got.Code, got.Body)
				}
			}
		})
	}
	if got := do(h, http.MethodGet, "/shape/site/preview/"+id+"/", peer, nil); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "Candidate page") {
		t.Errorf("on-host preview = %d %s", got.Code, got.Body)
	}
}
