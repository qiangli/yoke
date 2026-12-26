package external_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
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

var allSixPlatforms = []string{
	"darwin/amd64", "darwin/arm64",
	"linux/amd64", "linux/arm64",
	"windows/amd64", "windows/arm64",
}

// TestPinsMatchPublishedAssets compares each committed pin with the digest
// published upstream for the asset our own matcher picks, on every system.
// It needs the network: BASHY_LIVE_PINS=1 go test ./external -run Published
func TestPinsMatchPublishedAssets(t *testing.T) {
	if os.Getenv("BASHY_LIVE_PINS") != "1" {
		t.Skip("set BASHY_LIVE_PINS=1 to compare the pins with the published releases")
	}
	for _, spec := range []binmgr.GitHubSpec{act.Spec(""), bun.Spec(""), gh.Spec(""), grype.Spec(""), mise.Spec(""), osvscanner.Spec(""), rclone.Spec("")} {
		t.Run(spec.Name, func(t *testing.T) {
			t.Parallel()
			rel := fetchGitHubRelease(t, spec.Repo, spec.Version)
			for _, plat := range allSixPlatforms {
				goos, goarch, _ := strings.Cut(plat, "/")
				pin, ok := binmgr.PinnedSHA256(spec.Name, spec.Version, plat)
				if !ok {
					t.Logf("%s: no pin", plat)
					continue
				}
				var picked []string
				hit := false
				for _, a := range rel.Assets {
					if spec.AssetMatch(a.Name, goos, goarch) {
						picked = append(picked, a.Name)
						hit = hit || (len(picked) == 1 && a.Digest == "sha256:"+pin)
					}
				}
				if !hit {
					t.Errorf("%s: pin %s is not the first matched asset; matched %v", plat, pin, picked)
				}
			}
		})
	}

	t.Run("uv", func(t *testing.T) {
		t.Parallel()
		rel := fetchGitHubRelease(t, "astral-sh/uv", python.DefaultVersion)
		assets := map[string]string{
			"darwin/amd64":  "uv-x86_64-apple-darwin.tar.gz",
			"darwin/arm64":  "uv-aarch64-apple-darwin.tar.gz",
			"linux/amd64":   "uv-x86_64-unknown-linux-gnu.tar.gz",
			"linux/arm64":   "uv-aarch64-unknown-linux-gnu.tar.gz",
			"windows/amd64": "uv-x86_64-pc-windows-msvc.zip",
			"windows/arm64": "uv-aarch64-pc-windows-msvc.zip",
		}
		checkExactAssets(t, "uv", python.DefaultVersion, rel, assets)
	})

	t.Run("uv-musl", func(t *testing.T) {
		t.Parallel()
		rel := fetchGitHubRelease(t, "astral-sh/uv", python.MuslUvVersion)
		assets := map[string]string{
			"linux/amd64": "uv-x86_64-unknown-linux-musl.tar.gz",
			"linux/arm64": "uv-aarch64-unknown-linux-musl.tar.gz",
		}
		checkExactAssets(t, "uv-musl", python.MuslUvVersion, rel, assets)
	})

	t.Run("cmake", func(t *testing.T) {
		t.Parallel()
		v := cmake.DefaultVersion
		rel := fetchGitHubRelease(t, "Kitware/CMake", "v"+v)
		assets := map[string]string{
			"darwin/amd64":  "cmake-" + v + "-macos-universal.tar.gz",
			"darwin/arm64":  "cmake-" + v + "-macos-universal.tar.gz",
			"linux/amd64":   "cmake-" + v + "-linux-x86_64.tar.gz",
			"linux/arm64":   "cmake-" + v + "-linux-aarch64.tar.gz",
			"windows/amd64": "cmake-" + v + "-windows-x86_64.zip",
			"windows/arm64": "cmake-" + v + "-windows-arm64.zip",
		}
		checkExactAssets(t, "cmake", v, rel, assets)
	})

	t.Run("go", func(t *testing.T) {
		t.Parallel()
		body := fetchURL(t, "https://go.dev/dl/?mode=json&include=all")
		var releases []struct {
			Version string `json:"version"`
			Files   []struct {
				OS     string `json:"os"`
				Arch   string `json:"arch"`
				Kind   string `json:"kind"`
				SHA256 string `json:"sha256"`
			} `json:"files"`
		}
		if err := json.Unmarshal(body, &releases); err != nil {
			t.Fatal(err)
		}
		want := "go" + gotoolchain.DefaultVersion
		digests := map[string]string{}
		for _, r := range releases {
			if r.Version == want {
				for _, f := range r.Files {
					if f.Kind == "archive" {
						digests[f.OS+"/"+f.Arch] = f.SHA256
					}
				}
			}
		}
		for _, plat := range allSixPlatforms {
			pin, ok := binmgr.PinnedSHA256("go", gotoolchain.DefaultVersion, plat)
			if !ok {
				t.Errorf("%s: no pin", plat)
				continue
			}
			if got := digests[plat]; got != pin {
				t.Errorf("%s: pin %s != published %s", plat, pin, got)
			}
		}
	})

	t.Run("helm", func(t *testing.T) {
		t.Parallel()
		v := helm.DefaultVersion
		for _, plat := range allSixPlatforms {
			goos, goarch, _ := strings.Cut(plat, "/")
			pin, ok := binmgr.PinnedSHA256("helm", v, plat)
			if !ok {
				t.Errorf("%s: no pin", plat)
				continue
			}
			u := "https://get.helm.sh/helm-" + v + "-" + goos + "-" + goarch + ".tar.gz.sha256sum"
			fields := strings.Fields(string(fetchURL(t, u)))
			if len(fields) == 0 || fields[0] != pin {
				t.Errorf("%s: pin %s != published %q", plat, pin, fields)
			}
		}
	})

	t.Run("kubectl", func(t *testing.T) {
		t.Parallel()
		v := kubectl.DefaultVersion
		for _, plat := range allSixPlatforms {
			goos, goarch, _ := strings.Cut(plat, "/")
			pin, ok := binmgr.PinnedSHA256("kubectl", v, plat)
			if !ok {
				t.Errorf("%s: no pin", plat)
				continue
			}
			ext := ""
			if goos == "windows" {
				ext = ".exe"
			}
			u := "https://dl.k8s.io/release/" + v + "/bin/" + goos + "/" + goarch + "/kubectl" + ext + ".sha256"
			got := strings.TrimSpace(string(fetchURL(t, u)))
			if got != pin {
				t.Errorf("%s: pin %s != published %s", plat, pin, got)
			}
		}
	})

	regRepos := map[string]string{
		"doctl":      "digitalocean/doctl",
		"gitea":      "go-gitea/gitea",
		"karmadactl": "karmada-io/karmada",
		"rg":         "BurntSushi/ripgrep",
		"tofu":       "opentofu/opentofu",
	}
	for name, repo := range regRepos {
		name, repo := name, repo
		t.Run("registry/"+name, func(t *testing.T) {
			t.Parallel()
			e, ok := registry.Lookup(name)
			if !ok {
				t.Fatalf("registry entry %q not found", name)
			}
			rel := fetchGitHubRelease(t, repo, e.DefaultVersion)
			byDigest := map[string]string{}
			for _, a := range rel.Assets {
				if d, ok := strings.CutPrefix(a.Digest, "sha256:"); ok {
					byDigest[d] = a.Name
				}
			}
			for _, plat := range allSixPlatforms {
				pin, ok := binmgr.PinnedSHA256(name, e.DefaultVersion, plat)
				if !ok {
					t.Logf("%s: no pin", plat)
					continue
				}
				if _, found := byDigest[pin]; !found {
					t.Errorf("%s: pin %s not found in %s@%s release digests", plat, pin, repo, e.DefaultVersion)
				}
			}
		})
	}
}

type ghRelease struct {
	Assets []struct{ Name, Digest string }
}

func fetchGitHubRelease(t *testing.T, repo, tag string) ghRelease {
	t.Helper()
	body := fetchURL(t, "https://api.github.com/repos/"+repo+"/releases/tags/"+tag)
	var rel ghRelease
	if err := json.Unmarshal(body, &rel); err != nil || len(rel.Assets) == 0 {
		t.Fatalf("%s@%s: no assets: %v", repo, tag, err)
	}
	return rel
}

func fetchURL(t *testing.T, url string) []byte {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func checkExactAssets(t *testing.T, name, version string, rel ghRelease, assets map[string]string) {
	t.Helper()
	byName := map[string]string{}
	for _, a := range rel.Assets {
		byName[a.Name] = a.Digest
	}
	for plat, asset := range assets {
		pin, ok := binmgr.PinnedSHA256(name, version, plat)
		if !ok {
			t.Errorf("%s: no pin", plat)
			continue
		}
		if got := byName[asset]; got != "sha256:"+pin {
			t.Errorf("%s (%s): pin %s != published %s", plat, asset, pin, got)
		}
	}
}
