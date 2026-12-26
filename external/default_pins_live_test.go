package external_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/qiangli/yoke/external/act"
	"github.com/qiangli/yoke/external/bun"
	"github.com/qiangli/yoke/external/gh"
	"github.com/qiangli/yoke/external/grype"
	"github.com/qiangli/yoke/external/mise"
	"github.com/qiangli/yoke/external/osvscanner"
	"github.com/qiangli/yoke/external/rclone"
	"github.com/qiangli/yoke/pkg/binmgr"
)

// TestPinsMatchPublishedAssets compares each committed pin with the digest
// GitHub publishes for the asset our own matcher picks, on every system.
// It needs the network: BASHY_LIVE_PINS=1 go test ./external -run Published
func TestPinsMatchPublishedAssets(t *testing.T) {
	if os.Getenv("BASHY_LIVE_PINS") != "1" {
		t.Skip("set BASHY_LIVE_PINS=1 to compare the pins with the published releases")
	}
	for _, spec := range []binmgr.GitHubSpec{act.Spec(""), bun.Spec(""), gh.Spec(""), grype.Spec(""), mise.Spec(""), osvscanner.Spec(""), rclone.Spec("")} {
		t.Run(spec.Name, func(t *testing.T) {
			t.Parallel()
			resp, err := http.Get("https://api.github.com/repos/" + spec.Repo + "/releases/tags/" + spec.Version)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var rel struct {
				Assets []struct{ Name, Digest string }
			}
			if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil || len(rel.Assets) == 0 {
				t.Fatalf("no assets: HTTP %d %v", resp.StatusCode, err)
			}
			for _, plat := range []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"} {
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
}
