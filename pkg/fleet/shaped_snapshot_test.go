package fleet

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestImportShapedOwnerRoute(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	if err := os.Mkdir(filepath.Join(config, "outpost"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "outpost", "agent.json"), []byte(`{"oauth2_email":"member@example.test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	revision := strings.Repeat("1", 40)
	snapshot := ShapedSnapshot{Revision: revision, Files: []SnapshotFile{
		{Path: ".gitignore", Mode: "0100644", Content: []byte("nested/\n")},
		{Path: "nested/owner.txt", Mode: "0100644", Content: []byte("owner snapshot\n")},
		{Path: "script.sh", Mode: "0100755", Content: []byte("#!/bin/sh\n")},
	}}
	var pulls atomic.Int32
	server := mcp.NewServer(&mcp.Implementation{Name: "owner", Version: "1"}, nil)
	// Mirrors the site adapter's shape output: an untyped result, so the
	// declared output schema does not type the base64 content as an array.
	type output struct {
		Result any `json:"result"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "shape_pull"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, output, error) {
		pulls.Add(1)
		return nil, output{Result: snapshot}, nil
	})
	router := http.NewServeMux()
	router.Handle("/app/owner-app/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("X-Periscope-User") != "member@example.test" || req.Header.Get("X-Forwarded-Prefix") != "/app/owner-app" {
			t.Errorf("missing member identity or hub-ingress prefix: %q %q", req.Header.Get("X-Periscope-User"), req.Header.Get("X-Forwarded-Prefix"))
			http.Error(w, "member required", http.StatusForbidden)
			return
		}
		router.ServeHTTP(w, req)
	}))
	defer upstream.Close()

	route := upstream.URL + "/app/owner-app"
	catalog := New(WithRoot(t.TempDir()))
	if err := catalog.SaveApp(App{Name: "copy", Type: AppTypeShaped, Source: route + "/"}); err != nil {
		t.Fatal(err)
	}
	app, ok := catalog.App("copy")
	if !ok || app.Upstream != route || app.Source != shapedManagedDir("copy") || pulls.Load() != 1 {
		t.Fatalf("app = %+v, pulls = %d", app, pulls.Load())
	}
	if got, err := os.ReadFile(filepath.Join(app.Source, "nested", "owner.txt")); err != nil || string(got) != "owner snapshot\n" {
		t.Fatalf("checkout file = %q, %v", got, err)
	}
	repo, err := gogit.PlainOpen(app.Source)
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []plumbing.ReferenceName{ShapedUpstreamBranch, plumbing.NewBranchReferenceName(shapedBaseBranch)} {
		if got, err := repo.Reference(ref, true); err != nil || got.Hash() != head.Hash() {
			t.Fatalf("%s = %v, %v", ref, got, err)
		}
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil || len(commit.ParentHashes) != 0 || SnapshotRevision(commit) != revision {
		t.Fatalf("wrong first commit: %v, %v", commit, err)
	}
	tree, err := commit.Tree()
	if err != nil {
		t.Fatal(err)
	}
	entry, err := tree.FindEntry("script.sh")
	if err != nil || entry.Mode != filemode.Executable {
		t.Fatalf("script mode = %+v, %v", entry, err)
	}
	if err := catalog.SaveApp(app); err != nil {
		t.Fatal(err)
	}
	if updated, _ := catalog.App(app.Name); updated.Upstream != route || pulls.Load() != 1 {
		t.Fatalf("record edit changed upstream: %+v, pulls = %d", updated, pulls.Load())
	}
}

// An account the owner's outpost does not admit is told why and how to fix
// it, not a bare "Unauthorized" (Sprint 840 copy/1-take, outsider).
func TestFetchShapedSnapshotDeniedNamesAccessFix(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		_, err := FetchShapedSnapshot(context.Background(), owner.URL+"/app/owner-app", "outsider@example.test")
		owner.Close()
		if !errors.Is(err, ErrOwnerAppDenied) || !strings.Contains(err.Error(), "bashy member accept") || !strings.Contains(err.Error(), "owner-app") {
			t.Fatalf("status %d: err = %v, want the access cause and the invitation fix", status, err)
		}
	}
}
