// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/shape/appserver"
)

func TestServerCopyDataModeUsesUpstreamTip(t *testing.T) {
	dir := t.TempDir()
	repo, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func(revision, mode string, parent plumbing.Hash) plumbing.Hash {
		t.Helper()
		hash, err := fleet.StoreShapedSnapshot(repo, fleet.ShapedSnapshot{
			Revision: strings.Repeat(revision, 40),
			Files: []fleet.SnapshotFile{{
				Path: appserver.File, Mode: "0100644",
				Content: []byte(`{"copy":{"data":"` + mode + `"},"server":{"args":["$ADDR"]}}`),
			}},
		}, parent)
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}
	upstream := snapshot("1", appserver.DataUpstream, plumbing.ZeroHash)
	active := snapshot("2", appserver.DataMerge, upstream)
	if err := repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, active)); err != nil {
		t.Fatal(err)
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(fleet.ShapedUpstreamBranch, upstream)); err != nil {
		t.Fatal(err)
	}
	app := &shapedApp{name: "copy", repo: dir, servers: &shapedServers{}}
	if mode, err := app.copyDataMode(); err != nil || mode != appserver.DataOwn {
		t.Fatalf("owner mode = %q, %v", mode, err)
	}
	app.upstream = "https://satellite.example.test/matrix/h/owner/app/club"
	if mode, err := app.copyDataMode(); err != nil || mode != appserver.DataUpstream {
		t.Fatalf("copy mode = %q, %v", mode, err)
	}

	merge := snapshot("3", appserver.DataMerge, upstream)
	if err := repo.Storer.SetReference(plumbing.NewHashReference(fleet.ShapedUpstreamBranch, merge)); err != nil {
		t.Fatal(err)
	}
	commit, err := repo.CommitObject(active)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	app.serveTree(w, httptest.NewRequest(http.MethodGet, "/", nil), commit, "", "member", t.TempDir())
	if body := w.Body.String(); w.Code != http.StatusServiceUnavailable ||
		!strings.Contains(body, "data mode merge is declared by the app's author and is not built yet") ||
		!strings.Contains(body, "bashy app show 'copy'") {
		t.Fatalf("merge server response = %d %q", w.Code, body)
	}
	if app.servers.running() != 0 || len(app.servers.builds) != 0 {
		t.Fatal("merge refusal started a build or server")
	}
}

func TestOwnerDataRelayForwardsWithMemberIdentity(t *testing.T) {
	const member = "member@example.test"
	spoofed := []string{"Authorization", "Proxy-Authorization", "Cookie", "Forwarded",
		"Remote-Email", "Remote-User", "X-Outpost-Identity-Sig", "X-Periscope-Role", "X-Bashy-Facet"}
	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.EscapedPath() != "/app/club/api/a%2Fb" || r.URL.RawQuery != "q=a%2Bb&q=2" {
			t.Errorf("owner received %s %s", r.Method, r.URL.RequestURI())
		}
		if body, err := io.ReadAll(r.Body); err != nil || string(body) != "change" {
			t.Errorf("owner body = %q, %v", body, err)
		}
		if got := r.Header.Values("X-Periscope-User"); len(got) != 1 || got[0] != member {
			t.Errorf("owner identity = %v, want member identity", got)
		}
		// The loopback route stands in for hub ingress: the forwarded prefix
		// is the owner app route's, never the copy's spoofed value.
		if got := r.Header.Values("X-Forwarded-Prefix"); len(got) != 1 || got[0] != "/app/club" {
			t.Errorf("owner forwarded prefix = %v, want the route's /app/club", got)
		}
		for _, name := range spoofed {
			if r.Header.Get(name) != "" {
				t.Errorf("owner received copy's %s header", name)
			}
		}
		if r.Header.Get("Content-Type") != "text/plain" {
			t.Error("owner did not receive content type")
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "accepted")
	}))
	defer owner.Close()
	app := shapedApp{name: "copy", upstream: owner.URL + "/app/club", opts: ShapeOptions{Email: member}}
	relayURL, relay, err := app.startDataRelay(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	req, err := http.NewRequest(http.MethodPatch, relayURL+"api/a%2Fb?q=a%2Bb&q=2", strings.NewReader("change"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range spoofed {
		req.Header.Set(name, "spoofed")
	}
	req.Header.Set("X-Periscope-User", "spoofed")
	req.Header.Set("Content-Type", "text/plain")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if body, err := io.ReadAll(res.Body); err != nil || res.StatusCode != http.StatusAccepted || string(body) != "accepted" {
		t.Fatalf("relay response = %d %q, %v", res.StatusCode, body, err)
	}
}
