package git

import (
	"os"
	"os/exec"
	"testing"
)

// TestBillyOSFSBuildsForAIX compiles the managed go-billy fork's osfs package
// (external/go-billy, selected by the go.mod replace) for aix/ppc64.
//
// Upstream constrains os_posix.go to `!plan9 && !windows && !wasm` and locks
// with unix.Flock there. aix is a unix without flock(2), so
// golang.org/x/sys/unix has no Flock for it and the file selected for aix did
// not compile — which took down every aix build that reaches this package
// through go-git. The fork now excludes aix from os_posix.go and carries
// os_aix.go, whose Lock fails closed instead of pretending to serialize.
func TestBillyOSFSBuildsForAIX(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go toolchain not on PATH: %v", err)
	}
	cmd := exec.Command(goBin, "build", "github.com/go-git/go-billy/v5/osfs")
	cmd.Env = append(os.Environ(), "GOOS=aix", "GOARCH=ppc64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go-billy osfs does not compile for aix/ppc64 (%v):\n%s\n"+
			"Keep `&& !aix` on external/go-billy/osfs/os_posix.go and keep os_aix.go beside it "+
			"(see external/go-billy/README.yoke.md, Re-syncing), "+
			"then run: GOOS=aix GOARCH=ppc64 go build github.com/go-git/go-billy/v5/osfs", err, out)
	}
}
