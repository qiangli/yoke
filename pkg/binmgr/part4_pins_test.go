package binmgr

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPart4CommittedPinsPresent(t *testing.T) {
	sixPlatforms := []string{
		"darwin/amd64", "darwin/arm64",
		"linux/amd64", "linux/arm64",
		"windows/amd64", "windows/arm64",
	}
	for _, tc := range []struct {
		name, version string
	}{
		{"kubectl", "v1.38.0"},
		{"helm", "v4.3.3"},
		{"go", "1.27.5"},
		{"osv-scanner", "v2.7.0"},
		{"act", "v0.2.99"},
		{"mise", "v2026.12.19"},
		{"bun", "bun-v1.4.2"},
		{"cmake", "4.3.3"},
		{"uv", "0.13.0"},
	} {
		for _, plat := range sixPlatforms {
			sha, ok := PinnedSHA256(tc.name, tc.version, plat)
			if !ok || len(sha) != 64 {
				t.Errorf("missing or invalid sha256 pin for %s@%s/%s: %q (ok=%v)", tc.name, tc.version, plat, sha, ok)
			}
		}
	}
	// grype@v0.120.1 ships 5 platforms (upstream returns 404 for windows/arm64).
	for _, plat := range sixPlatforms[:5] {
		if sha, ok := PinnedSHA256("grype", "v0.120.1", plat); !ok || len(sha) != 64 {
			t.Errorf("missing or invalid sha256 pin for grype@v0.120.1/%s", plat)
		}
	}
}

func TestPart4RequireCommittedSHA256RefusesMissing(t *testing.T) {
	tool := Tool{
		Name:                   "no-such-tool",
		Version:                "v0.0.1",
		RequireCommittedSHA256: true,
		Assets: map[string]Asset{
			Platform(): {URL: "https://example.invalid/tool.tar.gz"},
		},
	}
	_, _, err := installLayout(tool)
	if err == nil || !strings.Contains(err.Error(), "bashy self update") {
		t.Fatalf("err = %v; want error naming 'bashy self update'", err)
	}
	if strings.Contains(err.Error(), "pins.go") {
		t.Fatalf("err = %v; must not name source file pins.go", err)
	}
}

func TestPart4DownloadSizeLimitRefusesOversized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("a"), 2048))
	}))
	defer srv.Close()

	orig := maxDownloadBytes
	maxDownloadBytes = 1024
	t.Cleanup(func() { maxDownloadBytes = orig })

	var buf bytes.Buffer
	_, _, _, err := download(context.Background(), srv.URL, &buf)
	if err == nil || !strings.Contains(err.Error(), "exceeds size limit") {
		t.Fatalf("err = %v; want size limit refusal", err)
	}
}
