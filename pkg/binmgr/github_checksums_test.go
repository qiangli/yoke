package binmgr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResolveGitHubUsesDeclaredChecksumTemplate(t *testing.T) {
	oldAPI := githubAPI
	t.Cleanup(func() { githubAPI = oldAPI })
	assetName := "fixture-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	digest := strings.Repeat("b", 64)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/vendor/fixture/releases/latest":
			_ = json.NewEncoder(w).Encode(ghRelease{TagName: "rust-v2.0.0", Assets: []ghAsset{{Name: assetName, URL: server.URL + "/asset"}}})
		case "/rust-v2.0.0/SHA256SUMS":
			_, _ = w.Write([]byte(strings.Repeat("a", 64) + "  " + assetName + ".sig\n" + digest + "  " + assetName + "\n"))
		case "/asset":
			_, _ = w.Write([]byte("not the checksummed artifact"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("BASHY_BIN_CACHE", t.TempDir())
	githubAPI = server.URL

	tool, err := ResolveGitHub(context.Background(), GitHubSpec{
		Name: "fixture", Repo: "vendor/fixture", Tree: true, Entrypoint: "bin/fixture",
		AssetName: assetName, VersionPrefix: "rust-v", ChecksumsURL: server.URL + "/rust-v{version}/SHA256SUMS",
	})
	if err != nil {
		t.Fatal(err)
	}
	asset := tool.Assets[Platform()]
	if tool.Version != "2.0.0" || asset.SHA256 != digest || asset.URL != server.URL+"/asset" {
		t.Fatalf("resolved = %+v", tool)
	}
	dir, exe, err := installLayout(tool)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(exe), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("older cache entry"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := markTreeComplete(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallUpgrade(context.Background(), tool); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("Ensure mismatch error = %v", err)
	}
}
