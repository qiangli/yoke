package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBuildsForAIX pins Sprint 832 story d357b2789007: ./git must compile
// for GOOS=aix GOARCH=ppc64 (the crossvet aix canary reaches it through
// pkg/lens/provider and pkg/fleet). Upstream go-git v5.19.3 has no aix
// worktree file (isSymlinkWindowsNonAdmin undefined) and upstream go-billy
// calls unix.Flock, which x/sys/unix lacks on aix; both are fixed in the
// managed copies under external/ (see external/go-git/README.yoke.md). A
// host-GOOS test run cannot see either break, so this cross-builds.
func TestBuildsForAIX(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain unavailable")
	}
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "./git")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOOS=aix", "GOARCH=ppc64", "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("GOOS=aix GOARCH=ppc64 go build ./git failed: %v\n%s\n"+
			"fix: keep the aix variants in external/go-git (worktree_aix.go) and "+
			"external/go-billy (osfs/os_aix.go) and the go.mod replaces pointing at them; "+
			"reproduce with: GOOS=aix GOARCH=ppc64 GOWORK=off go vet ./git",
			err, strings.TrimSpace(string(out)))
	}
}
