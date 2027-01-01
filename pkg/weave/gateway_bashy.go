package weave

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/qiangli/yoke/pkg/binmgr"
)

// ErrGatewayBashyMissing is the loud, actionable form of a gate that cannot
// start: bashy is not anywhere this program knows to look. It is not an
// upgrade problem — the installed bashy may be current — and the text says
// the real fix instead.
var ErrGatewayBashyMissing = errors.New("bashy executable missing")

// bashyName is the gate binary's name on an OS: "bashy.exe" on Windows,
// "bashy" everywhere else.
func bashyName(goos string) string {
	if goos == "windows" {
		return "bashy.exe"
	}
	return "bashy"
}

// gatewayBashyExecutable is the running program, a seam for tests. The
// conductor runs inside whichever program embeds it — the outpost daemon or
// the foreground bashy — and the paired bashy is looked up beside that one.
var gatewayBashyExecutable = os.Executable

// gatewayBashySibling returns the bashy beside the running program, following
// installation links (a symlinked outpost resolves beside the real binary).
func gatewayBashySibling(executable func() (string, error)) string {
	if executable == nil {
		executable = os.Executable
	}
	exe, err := executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Join(filepath.Dir(exe), bashyName(runtime.GOOS))
}

// gatewayBashyExecutableFile reports whether path is a runnable regular file
// (an execute bit on unix; any regular file on windows).
func gatewayBashyExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0111 != 0)
}

// gatewayBashyCandidates are the stable user and managed cache locations
// checked after PATH: a service-started program inherits a PATH that omits
// the user's install directory, exactly the launchd/systemd case.
func gatewayBashyCandidates() []string {
	var dirs []string
	if sibling := gatewayBashySibling(nil); sibling != "" {
		dirs = append(dirs, filepath.Dir(sibling))
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, "bin"), filepath.Join(home, ".local", "bin"))
	}
	dirs = append(dirs, "/usr/local/bin", "/opt/homebrew/bin")
	if cache, err := os.UserCacheDir(); err == nil {
		dirs = append(dirs, filepath.Join(cache, "outpost", "bin"))
	}
	paths := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		paths = append(paths, filepath.Join(dir, bashyName(runtime.GOOS)))
	}
	return paths
}

// resolveGatewayBashy finds the bashy that answers the gateway gate without
// relying on PATH alone. The search is the one the outpost pairs bashy by
// (internal/bashypath in the outpost module, which this module cannot import):
// the program beside the running one, then $OUTPOST_BASHY_BIN, then PATH,
// then the usual install folders, and finally the managed cache. It is
// mirrored here deliberately — same order, same names, same error — so the
// outpost's resolver stays the single definition until it can move into yoke.
func resolveGatewayBashy(executable func() (string, error)) (string, error) {
	if p := gatewayBashySibling(executable); gatewayBashyExecutableFile(p) {
		return p, nil
	}
	if p := strings.TrimSpace(os.Getenv("OUTPOST_BASHY_BIN")); p != "" {
		if !gatewayBashyExecutableFile(p) {
			return "", fmt.Errorf("OUTPOST_BASHY_BIN=%q is not executable", p)
		}
		return filepath.Abs(p)
	}
	if p, err := exec.LookPath(bashyName(runtime.GOOS)); err == nil {
		return filepath.Abs(p)
	}
	for _, p := range gatewayBashyCandidates() {
		if gatewayBashyExecutableFile(p) {
			return p, nil
		}
	}
	// Versioned binmgr cache entries are immutable; the gate uses one as-is.
	if p := binmgr.CachedBinary("bashy"); p != "" && gatewayBashyExecutableFile(p) {
		return p, nil
	}
	return "", fmt.Errorf("%w: install the paired bashy beside this program or set OUTPOST_BASHY_BIN to a local executable", ErrGatewayBashyMissing)
}
