// Package python provisions the Python toolchain on demand via astral-sh/uv —
// a single self-contained binary that itself downloads + manages CPython. So
// `bashy python`/`pip`/`uv` all work on a bare node with no system Python:
// binmgr fetches uv (download → sha256-verify → cache), then uv provisions
// CPython on first `python`/`pip` use. No embedding. uv is Apache-2.0/MIT.
package python

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/external/notrack"
	"github.com/qiangli/yoke/pkg/binmgr"
	"github.com/qiangli/yoke/pkg/muslrt"
)

// DefaultVersion pins the uv release fetched when none is requested: 0.13.0 is the
// oldest uv that ships CPython 3.15.0 final. Override with $BASHY_UV_VERSION.
const DefaultVersion = "0.13.0"

// DefaultPython is the CPython line a Bash# island gets when neither the
// project (.python-version) nor the caller names one: uv installs the newest
// patch of this line from python-build-standalone (PSF-2.0). Override with
// $BASHY_PYTHON_VERSION.
const DefaultPython = "3.15"

// uvTriple maps Go's GOOS/GOARCH to uv's release triple + archive ext.
func uvTriple() (triple, ext string, err error) {
	var osPart string
	switch runtime.GOOS {
	case "linux":
		// A host without glibc (the FROM-scratch bashy image, musl distros)
		// cannot run uv's glibc build; uv's musl build is static.
		osPart = "unknown-linux-gnu"
		if !hasGlibc() {
			osPart = "unknown-linux-musl"
		}
	case "darwin":
		osPart = "apple-darwin"
	case "windows":
		osPart = "pc-windows-msvc"
	default:
		return "", "", fmt.Errorf("python/uv: unsupported OS %q", runtime.GOOS)
	}
	var arch string
	switch runtime.GOARCH {
	case "amd64":
		arch = "x86_64"
	case "arm64":
		arch = "aarch64"
	default:
		return "", "", fmt.Errorf("python/uv: unsupported arch %q", runtime.GOARCH)
	}
	ext = ".tar.gz"
	if runtime.GOOS == "windows" {
		ext = ".zip"
	}
	return arch + "-" + osPart, ext, nil
}

func uvToolName(musl bool) string {
	if musl {
		return "uv-musl"
	}
	return "uv"
}

// EnsureUv fetches (if needed) the uv binary and returns its cached path.
func EnsureUv(ctx context.Context, version string) (string, error) {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	explicit := version != ""
	pinned := DefaultVersion
	musl := needsMusl()
	toolName := uvToolName(musl)
	if musl {
		pinned = MuslUvVersion
	}
	if version == "" {
		version = pinned
	}
	if explicit && version != pinned {
		binmgr.WarnUnpinnedVersion(toolName, version)
	}
	triple, ext, err := uvTriple()
	if err != nil {
		return "", err
	}
	// The tarball extracts to uv-<triple>/{uv,uvx}; the Windows zip extracts
	// uv.exe at the root.
	entry := "uv-" + triple + "/uv"
	if runtime.GOOS == "windows" {
		entry = "uv.exe"
	}
	probe := binmgr.Tool{
		Name: toolName, Version: version,
		Assets: map[string]binmgr.Asset{
			binmgr.Platform(): {URL: "cached", Tree: true, Entrypoint: entry},
		},
	}
	if p, perr := binmgr.Ensure(ctx, probe); perr == nil {
		return p, nil
	}
	filename := "uv-" + triple + ext
	url := "https://github.com/astral-sh/uv/releases/download/" + version + "/" + filename
	sha, hasPin := binmgr.PinnedSHA256(toolName, version, binmgr.Platform())
	if !hasPin {
		sha, err = resolveSHA(ctx, url)
		if err != nil {
			return "", err
		}
	}
	tool := binmgr.Tool{
		Name:                   toolName,
		Version:                version,
		RequireCommittedSHA256: !explicit && version == pinned,
		Assets: map[string]binmgr.Asset{
			binmgr.Platform(): {URL: url, SHA256: sha, Tree: true, Entrypoint: entry},
		},
	}
	return binmgr.Ensure(ctx, tool)
}

// resolveSHA fetches the asset's .sha256 sidecar (astral publishes one per
// asset) and returns the digest. Fails — never returns empty — so binmgr's
// fail-closed verify always has a checksum (no unverified install).
func resolveSHA(ctx context.Context, assetURL string) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, assetURL+".sha256", nil)
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("python/uv: fetch sha256 sidecar: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("python/uv: sha256 sidecar HTTP %d for %s (version not found?)", resp.StatusCode, assetURL)
	}
	sc := bufio.NewScanner(resp.Body)
	if sc.Scan() {
		// Line is "<sha>  <filename>" (or just the hex).
		if f := strings.Fields(sc.Text()); len(f) > 0 {
			return f[0], nil
		}
	}
	return "", fmt.Errorf("python/uv: empty sha256 sidecar for %s", assetURL)
}

// run provisions uv then execs a uv-managed tool. python -> `uv run python`,
// pip -> `uv pip`, uv -> uv itself.
func run(ctx context.Context, mode string, args []string) error {
	uv, err := EnsureUv(ctx, os.Getenv("BASHY_UV_VERSION"))
	if err != nil {
		return err
	}
	binDir := filepath.Dir(uv)
	// Every mode can install or run CPython (`uv python install`, `uv run`).
	if err := EnsureMuslLoader(ctx); err != nil {
		return err
	}
	var argv []string
	switch mode {
	case "uv":
		argv = args
	case "python":
		argv = append([]string{"run", "python"}, args...)
	case "pip":
		argv = append([]string{"pip"}, args...)
	}
	c := binmgr.Command(ctx, uv, argv...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	env := append(os.Environ(), "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if mode == "python" || mode == "pip" {
		cwd, _ := os.Getwd()
		env = frontDoorEnv(env, cwd)
	}
	c.Env = uvEnv(notrack.Env(env))
	return c.Run()
}

// frontDoorEnv makes `bashy python|pip` use the managed interpreter like
// EnsureInterpreter: uv ignores host pythons unless the caller set
// UV_PYTHON_PREFERENCE, and the version is $BASHY_PYTHON_VERSION, else the
// nearest .python-version (left to uv), else DefaultPython.
func frontDoorEnv(env []string, cwd string) []string {
	get := func(k string) (string, bool) {
		for i := len(env) - 1; i >= 0; i-- {
			if v, ok := strings.CutPrefix(env[i], k+"="); ok {
				return v, true
			}
		}
		return "", false
	}
	if _, ok := get("UV_PYTHON_PREFERENCE"); !ok {
		env = append(env, "UV_PYTHON_PREFERENCE=only-managed")
	}
	if v := strings.TrimSpace(os.Getenv("BASHY_PYTHON_VERSION")); v != "" {
		return append(env, "UV_PYTHON="+v)
	}
	if hasPythonVersionFile(cwd) {
		return env
	}
	if _, ok := get("UV_PYTHON"); ok {
		return env
	}
	return append(env, "UV_PYTHON="+DefaultPython)
}

func hasPythonVersionFile(dir string) bool {
	for dir != "" {
		if _, err := os.Stat(filepath.Join(dir, ".python-version")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return false
}

// NewUvCmd / NewPythonCmd / NewPipCmd are the `bashy uv|python|pip` front-doors.
func NewUvCmd() *cobra.Command     { return newCmd("uv", "uv (Python package/project manager)", "uv") }
func NewPythonCmd() *cobra.Command { return newCmd("python", "Python interpreter via uv", "python") }
func NewPipCmd() *cobra.Command    { return newCmd("pip", "Python package installer via uv", "pip") }

func newCmd(use, short, mode string) *cobra.Command {
	return &cobra.Command{
		Use:                use,
		Short:              "Run " + short + ", auto-provisioned (download + verify + cache, no system Python needed)",
		DisableFlagParsing: true,
		SilenceUsage:       true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(cmd.Context(), mode, args)
		},
	}
}

// EnsureInterpreter provisions a uv-managed CPython and returns its absolute
// python executable. version is a uv python request ("3.15", "3.12.4", ""
// for DefaultPython). Only uv-MANAGED interpreters are considered — a host
// python on PATH is never returned, so the same request yields the same
// interpreter on every host. Idempotent: an installed interpreter is found
// without network I/O.
func EnsureInterpreter(ctx context.Context, version string) (string, error) {
	uv, err := EnsureUv(ctx, os.Getenv("BASHY_UV_VERSION"))
	if err != nil {
		return "", err
	}
	if version = strings.TrimSpace(version); version == "" {
		if version = strings.TrimSpace(os.Getenv("BASHY_PYTHON_VERSION")); version == "" {
			version = DefaultPython
		}
	}
	// A host without libc needs musl's loader before any CPython can run.
	if err := EnsureMuslLoader(ctx); err != nil {
		return "", err
	}
	env := uvEnv(notrack.Env(append(os.Environ(), "UV_PYTHON_PREFERENCE=only-managed", "UV_NO_CONFIG=1")))
	find := func() (string, error) {
		c := binmgr.Command(ctx, uv, "python", "find", version)
		c.Env = env
		out, err := c.Output()
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(out)), nil
	}
	if path, err := find(); err == nil && path != "" {
		return path, nil
	}
	fmt.Fprintf(os.Stderr, "note: installing CPython %s via uv — one-time, into uv's managed python dir\n", version)
	c := binmgr.Command(ctx, uv, "python", "install", version)
	c.Env = env
	c.Stdout, c.Stderr = os.Stderr, os.Stderr
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("python: uv python install %s: %w", version, err)
	}
	path, err := find()
	if err != nil || path == "" {
		return "", fmt.Errorf("python: uv python find %s after install: %w", version, err)
	}
	return path, nil
}

// hasGlibc reports whether this Linux host can run glibc-linked binaries.
func hasGlibc() bool { return muslrt.HasGlibc() }
