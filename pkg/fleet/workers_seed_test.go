package fleet

import (
	"os"
	"path/filepath"
	"testing"
)

// agy keeps its sign-in in a subdirectory of its config source. With only the
// bare file name on the allowlist it was never copied, and every delegated agy
// sign-in check ran signed out (found 2026-12-07 on a real host).
func TestSeedWorkerDirCopiesALoginFileInASubdirectory(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "antigravity-cli"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"oauth_creds.json": "top",
		filepath.Join("antigravity-cli", "antigravity-oauth-token"): "nested",
		filepath.Join("antigravity-cli", "settings.json"):           "not a login file",
	} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	seedWorkerDir(src, dst)
	for name, want := range map[string]string{
		"oauth_creds.json": "top",
		filepath.Join("antigravity-cli", "antigravity-oauth-token"): "nested",
	} {
		got, err := os.ReadFile(filepath.Join(dst, name))
		if err != nil || string(got) != want {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dst, "antigravity-cli", "settings.json")); err == nil {
		t.Error("a file outside the login allowlist was copied")
	}
}
