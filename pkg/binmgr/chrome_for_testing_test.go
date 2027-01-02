package binmgr

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// Chrome for Testing is pinned for every platform the shell is, at the same
// build, from the same official storage.
func TestChromeForTestingPinMatchesShell(t *testing.T) {
	shell, full := ChromeHeadlessShellTool(), ChromeForTestingTool()
	if full.Version != shell.Version {
		t.Fatalf("chrome-for-testing %s, chrome-headless-shell %s: must be the same build", full.Version, shell.Version)
	}
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	base := "https://storage.googleapis.com/chrome-for-testing-public/" + full.Version + "/"
	for platform, sa := range shell.Assets {
		a, ok := full.Assets[platform]
		if !ok {
			t.Errorf("%s: shell is pinned, chrome-for-testing is not", platform)
			continue
		}
		if !hex64.MatchString(a.SHA256) || !a.Tree || !strings.HasPrefix(a.URL, base) {
			t.Errorf("%s: bad pin %+v", platform, a)
		}
		// Same platform directory as the shell.
		if dir := strings.Split(strings.TrimPrefix(sa.URL, base), "/")[0]; !strings.HasPrefix(a.URL, base+dir+"/chrome-"+dir+".zip") {
			t.Errorf("%s: URL %s, want platform %s", platform, a.URL, dir)
		}
		name := filepath.Base(a.Entrypoint)
		switch {
		case strings.HasPrefix(platform, "darwin/"):
			if name != "Google Chrome for Testing" || !strings.Contains(a.Entrypoint, "/Google Chrome for Testing.app/Contents/MacOS/") {
				t.Errorf("%s: entrypoint %q", platform, a.Entrypoint)
			}
		case strings.HasPrefix(platform, "windows/"):
			if name != "chrome.exe" {
				t.Errorf("%s: entrypoint %q", platform, a.Entrypoint)
			}
		default:
			if name != "chrome" {
				t.Errorf("%s: entrypoint %q", platform, a.Entrypoint)
			}
		}
	}
	if len(full.Assets) != len(shell.Assets) {
		t.Errorf("chrome-for-testing has %d platforms, shell %d", len(full.Assets), len(shell.Assets))
	}
}

func zipWithSymlink(t *testing.T, link string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, mode os.FileMode, body string) {
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		h.SetMode(mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	add("app/Frameworks/F.framework/Versions/1/F", 0o755, "framework")
	add("app/Frameworks/F.framework/Versions/Current", os.ModeSymlink|0o755, link)
	add("app/MacOS/run", 0o755, "run")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func ensureZip(t *testing.T, archive []byte) (string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) }))
	defer srv.Close()
	t.Setenv("BASHY_BIN_CACHE", t.TempDir())
	return Ensure(context.Background(), Tool{Name: "bundle", Version: "1", Assets: map[string]Asset{Platform(): {
		URL: srv.URL + "/bundle.zip", SHA256: sha256hex(archive), Tree: true, Entrypoint: "app/MacOS/run",
	}}})
}

// A zip tree keeps its symlinks (the macOS Chrome for Testing .app needs
// them) and refuses a link that leaves the tree.
func TestEnsure_ExtractTreeZipSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a privilege on Windows; Windows bundles carry none")
	}
	path, err := ensureZip(t, zipWithSymlink(t, "1"))
	if err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(filepath.Dir(filepath.Dir(path)), "Frameworks", "F.framework", "Versions", "Current")
	if got, err := os.Readlink(current); err != nil || got != "1" {
		t.Fatalf("Versions/Current: link %q, err %v; want a symlink to 1", got, err)
	}
	if body, err := os.ReadFile(filepath.Join(current, "F")); err != nil || string(body) != "framework" {
		t.Fatalf("through the link: %q %v", body, err)
	}
	for _, bad := range []string{"../../../../../../outside", "/etc", ""} {
		if _, err := ensureZip(t, zipWithSymlink(t, bad)); err == nil {
			t.Errorf("symlink %q accepted", bad)
		}
	}
}
