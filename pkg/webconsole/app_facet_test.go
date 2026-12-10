// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/qiangli/yoke/pkg/coopauth"
)

// TestSetFacetHeadersDropsInbound: whatever a caller sends as a facet
// header, the app sees only the console's values.
func TestSetFacetHeadersDropsInbound(t *testing.T) {
	h := http.Header{}
	for _, k := range []string{FacetHeader, PrincipalHeader, CircleHeader, GroupsHeader} {
		h.Set(k, "spoofed")
	}
	setFacetHeaders(h, appFacet{Kind: FacetMember, Principal: "cloud:m@example.test", Circle: "c1", Groups: []string{"admin", " contractor ", "bad,group", ""}})
	want := map[string]string{FacetHeader: "member", PrincipalHeader: "cloud:m@example.test", CircleHeader: "c1", GroupsHeader: "admin,contractor"}
	for k, v := range want {
		if got := h.Values(k); len(got) != 1 || got[0] != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	h = http.Header{}
	h.Set(GroupsHeader, "admin")
	h.Set(PrincipalHeader, "os:owner")
	setFacetHeaders(h, appFacet{})
	if h.Get(FacetHeader) != FacetAnonymous || h.Get(PrincipalHeader) != "" || h.Get(GroupsHeader) != "" {
		t.Errorf("anonymous headers = %v", h)
	}
}

func TestBaseFacet(t *testing.T) {
	a := &shapedApp{owner: "cloud:owner@example.test"}
	for principal, want := range map[string]string{
		"":                         FacetAnonymous,
		"cloud:OWNER@example.test": FacetOwner,
		"visitor:abc":              FacetVisitor,
		"device:phone":             FacetAccount,
	} {
		if got := a.baseFacet(principal).Kind; got != want {
			t.Errorf("baseFacet(%q) = %s, want %s", principal, got, want)
		}
	}
}

// TestShapedServerAppData: with "data": "app" one process over the owner's
// data directory serves every caller, so what a visitor sends reaches the
// owner, and each request carries the caller's facet. Inbound facet headers
// are replaced. Without the field each principal keeps private data
// (TestShapedServerPerPrincipalRevision).
func TestShapedServerAppData(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	source, _, _, _, _ := serverAppSource(t, home)
	r, err := gogit.PlainOpen(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "shaped.json"),
		[]byte(`{"server": {"main": ".", "args": ["-addr", "$ADDR", "-data", "$DATA"], "data": "app"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("shaped.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("serverapp: app data", &gogit.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@example.test", When: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	p := serverPanel(source)
	h := newServerAppHarness(t, home, p)
	owner := h.s.shapedApp(p).ownerPrincipal()
	if owner == "" {
		t.Skip("no OS user to own the app data")
	}
	const visitor = "visitor:v1"
	spoof := http.Header{FacetHeader: {"owner"}, GroupsHeader: {"admin"}, PrincipalHeader: {owner}}
	if w := h.do(p, visitor, http.MethodPost, "/serverapp/", "visitor-request", spoof); w.Code != http.StatusOK {
		t.Fatalf("visitor POST = %d: %s", w.Code, w.Body.String())
	}
	got := h.do(p, owner, http.MethodGet, "/serverapp/", "", nil).Body.String()
	if !strings.Contains(got, "note=visitor-request ") || !strings.Contains(got, "facet=owner ") || !strings.Contains(got, "principal="+owner+" ") {
		t.Fatalf("owner sees %q; want the visitor's request and the owner facet", got)
	}
	got = h.do(p, visitor, http.MethodGet, "/serverapp/", "", spoof).Body.String()
	if !strings.Contains(got, "facet=visitor ") || !strings.Contains(got, "principal=visitor:v1 ") || !strings.Contains(got, "groups=\n") {
		t.Fatalf("visitor sees %q; want the visitor facet with spoofed headers dropped", got)
	}
	got = h.do(p, "", http.MethodGet, "/serverapp/", "", nil).Body.String()
	if !strings.Contains(got, "facet=anonymous ") || !strings.Contains(got, "note=visitor-request ") {
		t.Fatalf("anonymous sees %q; want the app data and the anonymous facet", got)
	}
	if n := h.s.servers.running(); n != 1 {
		t.Fatalf("running servers = %d, want one for the app", n)
	}

	// A member's facet comes from the server-level resolver.
	mr := withFacet(withPrincipal(httptest.NewRequest(http.MethodGet, "/serverapp/", nil), "device:m"),
		appFacet{Kind: FacetMember, Principal: "device:m", Groups: []string{"contractor"}})
	w := httptest.NewRecorder()
	coopauth.Mount("/serverapp", h.s.shapedApp(p).handler()).ServeHTTP(w, mr)
	if got := w.Body.String(); !strings.Contains(got, "facet=member ") || !strings.Contains(got, "groups=contractor") {
		t.Fatalf("member sees %q; want the member facet with its group", got)
	}
}
