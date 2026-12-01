package chat

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/qiangli/bash/pathconv"

	"github.com/qiangli/yoke/pkg/nativepath"
)

// Resolving an agent CLI must not depend on the launcher's inherited PATH.
//
// `bashy chat` is reached three ways with three different environments: an
// operator's login shell (PATH has everything), a supervised daemon —
// `bashy app serve`, `bashy meet serve`, `foreman serve` — started by a
// service manager, and a spawned agent's own shell-out. Only the first is a
// login shell. A daemon launched by launchd/systemd inherits a service PATH
// that does not include the per-user binary home, so an agent CLI installed
// exactly where the host-install contract says to put it (docs/user-bin-home.md:
// $DHNT_BIN_DIR, default ~/.local/bin) is invisible to it — the failure reads
// `exec: "claude": executable file not found in $PATH` while the operator can
// run `claude` from their own terminal, and the launch dies at the same place
// for every agent bound to that tool.
//
// This is the same defect binmgr.CachedBinary already records on the engine
// side ("callers then fell back to $PATH, which made a service definition's
// PATH load-bearing"); an agent CLI is no more willing to be found by a
// regenerated service PATH than podman was.
//
// So the search path is derived, not inherited: the launcher's PATH first — an
// operator who put a tool somewhere still wins — then the well-known per-user
// binary homes appended, never prepended, so nothing on the real PATH is
// shadowed by a stale copy in ~/bin.

// userBinDirs returns the per-user binary homes searched after $PATH.
//
// $DHNT_BIN_DIR is the host-install contract and comes first. The rest are the
// conventional per-user homes third-party agent CLIs install into (claude's
// installer writes ~/.local/bin; `go install` writes $GOBIN or ~/go/bin), and a
// dhnt host is expected to carry agent CLIs that dhnt did not install.
func userBinDirs() []string {
	var dirs []string
	add := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		for _, have := range dirs {
			if have == d {
				return
			}
		}
		dirs = append(dirs, d)
	}
	add(os.Getenv("DHNT_BIN_DIR"))
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return dirs
	}
	add(filepath.Join(home, ".local", "bin"))
	add(filepath.Join(home, "bin"))
	if gobin := os.Getenv("GOBIN"); gobin != "" {
		add(gobin)
	} else if gopath := os.Getenv("GOPATH"); gopath != "" {
		add(filepath.Join(gopath, "bin"))
	} else {
		add(filepath.Join(home, "go", "bin"))
	}
	return dirs
}

// executableFile reports whether p is a runnable regular file.
func executableFile(p string) bool {
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return fi.Mode()&0o111 != 0
}

// lookInUserBins finds tool in the per-user binary homes, honouring the same
// extension rules the OS applies to a bare name.
func lookInUserBins(tool string) string {
	exts := []string{""}
	if runtime.GOOS == "windows" {
		exts = nil
		for _, e := range filepath.SplitList(os.Getenv("PATHEXT")) {
			exts = append(exts, strings.ToLower(e))
		}
		if len(exts) == 0 {
			exts = []string{".exe", ".bat", ".cmd"}
		}
		if filepath.Ext(tool) != "" {
			exts = append([]string{""}, exts...)
		}
	}
	for _, dir := range userBinDirs() {
		for _, ext := range exts {
			p := filepath.Join(dir, tool+ext)
			if executableFile(p) {
				return p
			}
		}
	}
	return ""
}

// ResolveToolBinary returns an absolute path for an agent CLI, or "" when the
// name cannot be resolved anywhere this host knows to look.
//
// A name that already carries a path separator is the caller's explicit choice
// (an operator's `cli.binary: /opt/agents/claude`) and is returned untouched —
// resolution is for bare names only.
func ResolveToolBinary(tool string) string {
	tool = strings.TrimSpace(tool)
	if tool == "" {
		return ""
	}
	if strings.ContainsRune(tool, filepath.Separator) || strings.ContainsRune(tool, '/') {
		if runtime.GOOS == "windows" {
			// Program path only (never argv): an MSYS drive path (/c/...) is
			// not executable to Go's exec on Windows.
			return pathconv.NativePath(tool)
		}
		return tool
	}
	// The first-party agent CLI ("bashy", the genie backend) IS this binary:
	// resolve it to the running executable before any PATH search. A PATH
	// lookup can select a DIFFERENT bashy — on elephant (Windows) the shell's
	// inherited PATH named the outpost-installed bashy ahead of the candidate
	// the operator was running, so `bashy delegate --agent genie:…` from a new
	// build launched an old genie. The launcher and its genie must be the same
	// build; an operator who wants another one names its path in `cli.binary`.
	if p := lookSelf(tool); p != "" {
		return p
	}
	if p, err := exec.LookPath(tool); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
		return p
	}
	if p := lookInPathList(tool, os.Getenv("PATH"), runtime.GOOS == "windows", os.Getenv("PATHEXT")); p != "" {
		return p
	}
	return lookInUserBins(tool)
}

// lookInPathList searches a PATH value exec.LookPath cannot read. Inside the
// bashy shell on Windows PATH is often the POSIX spelling ("/c/bashy:/c/Windows",
// ':'-separated), which LookPath splits on ';' and so never finds a directory
// it holds. Each element is converted to a native path first.
func lookInPathList(tool, pathValue string, windows bool, pathext string) string {
	exts := []string{""}
	if windows {
		exts = nil
		for _, e := range filepath.SplitList(pathext) {
			exts = append(exts, strings.ToLower(e))
		}
		if len(exts) == 0 {
			exts = []string{".exe", ".bat", ".cmd"}
		}
		if filepath.Ext(tool) != "" {
			exts = append([]string{""}, exts...)
		}
	}
	for _, dir := range pathconv.SplitPathList(pathValue, windows) {
		if dir == "" {
			continue
		}
		if windows {
			dir = pathconv.NativePath(dir)
		}
		for _, ext := range exts {
			p := filepath.Join(dir, tool+ext)
			if executableFile(p) {
				return p
			}
		}
	}
	return ""
}

// lookSelf resolves the agent CLI "bashy" (the genie agent) to the running
// binary: it works when bashy was started by absolute path and is on no PATH,
// and it never picks another install of bashy that happens to be on PATH.
func lookSelf(tool string) string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	base := strings.ToLower(filepath.Base(exe))
	base = strings.TrimSuffix(base, ".exe")
	if strings.ToLower(strings.TrimSuffix(tool, ".exe")) != base {
		return ""
	}
	return exe
}

// toolPathEnv returns base with the per-user binary homes appended to PATH.
//
// The child gets the same view its launcher just used. Without this a resolved
// agent starts, then fails the moment it shells out to a sibling CLI that lives
// in the same directory it was itself found in — a launch that half-works is
// harder to diagnose than one that does not start.
func toolPathEnv(base []string) []string {
	return toolPathEnvFor(base, runtime.GOOS == "windows")
}

// toolPathEnvFor is toolPathEnv for an explicit target OS, so the Windows
// shape is testable on every host.
//
// PATH is located the way the target OS resolves the name, not by the literal
// "PATH=" prefix: a Windows block spells it "Path", and a prefix match that
// misses it appends a second entry holding only the bin homes — which os/exec's
// case-insensitive dedup then lets REPLACE the real one, so the child starts
// with a PATH of nothing but those homes and its own shell-outs fail with
// `executable file not found in %PATH%` (sprint 526, story 92f9dc4c: `bashy
// delegate` → genie → `outpost`). nativepath.SetPath rewrites the entry in
// place, keeps its spelling and leaves exactly one.
func toolPathEnvFor(base []string, windows bool) []string {
	dirs := userBinDirs()
	if len(dirs) == 0 {
		return nativepath.Collapse(base, windows)
	}
	sep := nativepath.PathListSeparator(windows)
	cur, _ := nativepath.LookupPath(base, windows)
	have := map[string]bool{}
	for _, d := range strings.Split(cur, sep) {
		have[d] = true
	}
	var extra []string
	for _, d := range dirs {
		if !have[d] {
			extra = append(extra, d)
		}
	}
	if len(extra) > 0 {
		if cur == "" {
			cur = strings.Join(extra, sep)
		} else {
			cur = cur + sep + strings.Join(extra, sep)
		}
	}
	return nativepath.SetPath(base, windows, cur)
}

// ErrToolNotFound explains a failed resolution in the terms the operator can
// act on: which tool, and where this host looked.
//
// `executable file not found in $PATH` names neither, and on a daemon whose
// $PATH is not the operator's own it points at the wrong environment entirely.
func ErrToolNotFound(tool string) error {
	dirs := append(filepath.SplitList(os.Getenv("PATH")), userBinDirs()...)
	return fmt.Errorf("agent CLI %q not found (searched %s); it has no managed pin, so bashy does not download it (pinned tools install themselves on first use, see `bashy tool show NAME`): install it or set its absolute path as `cli.binary` in the tool's catalog entry",
		tool, strings.Join(dirs, string(os.PathListSeparator)))
}
