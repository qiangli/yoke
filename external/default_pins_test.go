package external_test

import (
	"testing"

	"github.com/qiangli/yoke/external/act"
	"github.com/qiangli/yoke/external/bun"
	"github.com/qiangli/yoke/external/cmake"
	"github.com/qiangli/yoke/external/gh"
	"github.com/qiangli/yoke/external/gotoolchain"
	"github.com/qiangli/yoke/external/grype"
	"github.com/qiangli/yoke/external/helm"
	"github.com/qiangli/yoke/external/kubectl"
	"github.com/qiangli/yoke/external/mise"
	"github.com/qiangli/yoke/external/osvscanner"
	"github.com/qiangli/yoke/external/python"
	"github.com/qiangli/yoke/external/rclone"
	"github.com/qiangli/yoke/external/registry"
	"github.com/qiangli/yoke/pkg/binmgr"
)

// TestAllDefaultVersionsHaveCommittedPins checks that every downloaded tool's
// live DefaultVersion has a committed 64-hex SHA-256 pin in pkg/binmgr/pins.go
// for each shipped platform (unless explicitly exempted below).
//
// Exemptions (documented reasons):
//   - grype/windows/arm64: upstream anchore/grype does not ship windows/arm64 (HTTP 404).
//   - karmadactl/windows/*: upstream ships no Windows release asset.
//   - ollama/*: supply-chain policy forbids downloading third-party ollama releases (embedded runner used instead).
//   - rustup-init: unversioned download URL (static.rust-lang.org/rustup/dist/...).
//   - meshagent: built and released by bashy itself.
//   - node: pins embedded in external/node/node-22.23.2.sums (all 6 platforms).
//   - kopia, zot, seaweedfs, actrunner, pwsh, zigcc, clang: hashes embedded in their own packages.
func TestAllDefaultVersionsHaveCommittedPins(t *testing.T) {
	sixPlatforms := []string{
		"darwin/amd64", "darwin/arm64",
		"linux/amd64", "linux/arm64",
		"windows/amd64", "windows/arm64",
	}
	exempt := map[string]string{
		"grype/windows/arm64":      "upstream does not ship windows/arm64 (HTTP 404)",
		"karmadactl/windows/amd64": "upstream does not ship windows/amd64",
		"karmadactl/windows/arm64": "upstream does not ship windows/arm64",
		"ollama/darwin/amd64":      "supply-chain policy: no third-party ollama release download",
		"ollama/darwin/arm64":      "supply-chain policy: no third-party ollama release download",
		"ollama/linux/amd64":       "supply-chain policy: no third-party ollama release download",
		"ollama/linux/arm64":       "supply-chain policy: no third-party ollama release download",
		"ollama/windows/amd64":     "supply-chain policy: no third-party ollama release download",
		"ollama/windows/arm64":     "supply-chain policy: no third-party ollama release download",
	}

	tools := []struct {
		name    string
		version string
	}{
		{"act", act.DefaultVersion},
		{"bun", bun.DefaultVersion},
		{"cmake", cmake.DefaultVersion},
		{"gh", gh.DefaultVersion},
		{"go", gotoolchain.DefaultVersion},
		{"grype", grype.DefaultVersion},
		{"helm", helm.DefaultVersion},
		{"kubectl", kubectl.DefaultVersion},
		{"mise", mise.DefaultVersion},
		{"osv-scanner", osvscanner.DefaultVersion},
		{"uv", python.DefaultVersion},
		{"rclone", rclone.DefaultVersion},
	}

	for _, tc := range tools {
		if tc.version == "" || tc.version == "latest" {
			t.Errorf("%s DefaultVersion = %q; must be a fixed version", tc.name, tc.version)
			continue
		}
		for _, plat := range sixPlatforms {
			if _, ok := exempt[tc.name+"/"+plat]; ok {
				continue
			}
			sha, ok := binmgr.PinnedSHA256(tc.name, tc.version, plat)
			if !ok || len(sha) != 64 {
				t.Errorf("missing or invalid committed sha256 pin for %s@%s/%s: %q (ok=%v)", tc.name, tc.version, plat, sha, ok)
			}
		}
	}

	for _, plat := range []string{"linux/amd64", "linux/arm64"} {
		sha, ok := binmgr.PinnedSHA256("uv-musl", python.MuslUvVersion, plat)
		if !ok || len(sha) != 64 {
			t.Errorf("missing or invalid committed sha256 pin for uv-musl@%s/%s: %q (ok=%v)", python.MuslUvVersion, plat, sha, ok)
		}
	}

	for _, name := range registry.Names() {
		e, ok := registry.Lookup(name)
		if !ok || e.PreferHost {
			continue
		}
		if e.DefaultVersion == "" || e.DefaultVersion == "latest" {
			t.Errorf("registry %s DefaultVersion = %q; must be a fixed version", e.Name, e.DefaultVersion)
			continue
		}
		for _, plat := range sixPlatforms {
			if _, skip := exempt[e.Name+"/"+plat]; skip {
				continue
			}
			sha, ok := binmgr.PinnedSHA256(e.Name, e.DefaultVersion, plat)
			if !ok || len(sha) != 64 {
				t.Errorf("missing or invalid committed sha256 pin for registry %s@%s/%s: %q (ok=%v)", e.Name, e.DefaultVersion, plat, sha, ok)
			}
		}
	}
}
