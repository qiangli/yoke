// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

// Package nodebuild is the shared contained builder for Node/Vite apps, used by
// both `bashy app run` / webconsole serving and `shape verify`.
//
// Building a Vite app executes app-authored code (vite.config.* and its
// plugins), so every build runs inside a hardened container through `bashy oci`
// (`contain.LevelSandbox`), never at a weaker containment level. Where
// container containment is unavailable, Build refuses with contain.ErrUnavailable
// and names the fix.
//
// Two-phase isolation:
//   - Phase 1 (install, on cache miss only): mounts ONLY package.json and
//     package-lock.json (no vite.config.*, no app source, no .env*) and runs
//     `npm ci --ignore-scripts` with container networking allowed, caching the
//     resulting node_modules keyed by (lockfile digest, arch, image digest).
//     Lockfiles whose resolved URLs are not https://registry.npmjs.org/... are
//     refused before anything runs.
//   - Phase 2 (build): copies cached node_modules into an ephemeral sanitized
//     work directory (never mounting the shared cache into the build container)
//     and runs `npm run build` strictly offline (--network=none) with dropped
//     capabilities, read-only rootfs, private /tmp, scrubbed env, and hard
//     memory/swap/PIDs/time limits. Timed-out containers are forcibly removed.
package nodebuild

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/artifact"
	"github.com/qiangli/yoke/pkg/shape/contain"
	"github.com/qiangli/yoke/pkg/shape/selfbin"
)

// DefaultImage is the pinned multi-arch Node 22-slim image used for builds.
// Override with $BASHY_NODE_BUILD_IMAGE (must still be pinned by @sha256:...).
const DefaultImage = "docker.io/library/node:22-slim@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e"

// ImageEnv overrides DefaultImage when set.
const ImageEnv = "BASHY_NODE_BUILD_IMAGE"

const (
	DefaultTimeout  = 5 * time.Minute
	DefaultMaxRSS   = 2 << 30 // 2 GiB
	DefaultMaxProcs = 256

	containerSafePATH = "/usr/local/bin:/usr/bin:/bin"
)

var digestRefRe = regexp.MustCompile(`^[^@\s]+@(sha256:[0-9a-f]{64})$`)

// ResolveImage returns the digest-pinned container image reference and its
// sha256 digest. Mutable tags without @sha256:<64 hex> are refused.
func ResolveImage(override string) (ref, digest string, err error) {
	ref = strings.TrimSpace(override)
	if ref == "" {
		ref = strings.TrimSpace(os.Getenv(ImageEnv))
	}
	if ref == "" {
		ref = DefaultImage
	}
	m := digestRefRe.FindStringSubmatch(ref)
	if len(m) != 2 {
		return "", "", fmt.Errorf("nodebuild: image %q must be pinned by digest (NAME@sha256:<64 hex>)", ref)
	}
	return ref, m[1], nil
}

// ErrImageNotCached reports that the container engine is ready, but the pinned
// build image is not in the local cache. Serving and Build never pull
// implicitly; the user must run `bashy app run APP`, which shows the download
// size and asks first.
var ErrImageNotCached = errors.New("build image is not in the local cache")

// ImageNotCachedError is returned by Build when the engine is ready but the
// pinned build image is missing from the local cache. It unwraps to both
// ErrImageNotCached and contain.ErrUnavailable.
type ImageNotCachedError struct {
	Image string
	App   string
}

func (e *ImageNotCachedError) Error() string {
	app := strings.TrimSpace(e.App)
	if app == "" {
		app = "APP"
	}
	return fmt.Sprintf("build image is not in the local cache; run `bashy app run %s` — it shows the download size and asks first", app)
}

func (e *ImageNotCachedError) Unwrap() []error {
	return []error{ErrImageNotCached, contain.ErrUnavailable}
}

// ProbeResult reports container-engine and image readiness without starting a
// large download.
type ProbeResult struct {
	EngineReady bool
	ImageCached bool
	Arch        string // "amd64" or "arm64"
	Reason      string // populated when !EngineReady
}

// RunRequest describes one hardened container invocation (Phase 1 or Phase 2).
type RunRequest struct {
	Phase        string // "install" or "build"
	WorkDir      string
	Argv         []string
	EnvSet       map[string]string
	Image        string
	AllowNetwork bool
	Name         string
	Timeout      time.Duration
	MaxRSSBytes  uint64
	MaxProcs     int
}

// RunResult is the outcome of one container invocation.
type RunResult struct {
	ExitCode int
	Limited  string
	Output   string
}

// Runner is the container execution seam. Production uses BashyOCIRunner; tests
// inject a fake Runner to exercise containment, lockfiles, caching, and cleanup
// without needing a live container VM on macOS.
type Runner interface {
	Probe(ctx context.Context, image string) (ProbeResult, error)
	Run(ctx context.Context, req RunRequest) (RunResult, error)
	Cleanup(ctx context.Context, name string) error
}

// DefaultRunner returns the production runner backed by `bashy oci`.
func DefaultRunner() Runner {
	return BashyOCIRunner{}
}

// BashyOCIRunner executes builds through `contain.Run` at `contain.LevelSandbox`
// using `contain.BashyOCI` with hardened flags.
type BashyOCIRunner struct {
	// Bin overrides the bashy executable path; empty resolves the running binary.
	Bin string
}

func (r BashyOCIRunner) bin() string {
	if strings.TrimSpace(r.Bin) != "" {
		return r.Bin
	}
	return selfbin.Resolve("")
}

// Probe checks engine reachability via `bashy oci info` (which never triggers a
// silent podman-machine download) and checks whether image is already present.
func (r BashyOCIRunner) Probe(ctx context.Context, image string) (ProbeResult, error) {
	infoCtx, infoCancel := context.WithTimeout(ctx, 30*time.Second)
	defer infoCancel()
	bin := r.bin()
	cmd := exec.CommandContext(infoCtx, bin, "oci", "info", "--format", "{{.Host.Arch}}")
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		reason := strings.TrimSpace(errBuf.String())
		if reason == "" {
			reason = err.Error()
		}
		return ProbeResult{
			EngineReady: false,
			ImageCached: false,
			Arch:        normalizeArch(runtime.GOARCH),
			Reason:      reason,
		}, nil
	}
	arch := normalizeArch(strings.TrimSpace(out.String()))
	if arch == "" {
		arch = normalizeArch(runtime.GOARCH)
	}
	imgCtx, imgCancel := context.WithTimeout(ctx, 30*time.Second)
	defer imgCancel()
	cached := exec.CommandContext(imgCtx, bin, "oci", "image", "exists", image).Run() == nil
	return ProbeResult{
		EngineReady: true,
		ImageCached: cached,
		Arch:        arch,
	}, nil
}

// Run executes req inside a hardened `contain.LevelSandbox` container.
func (r BashyOCIRunner) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	outFile, err := os.CreateTemp("", "nodebuild-out-")
	if err != nil {
		return RunResult{}, err
	}
	defer os.Remove(outFile.Name())
	defer outFile.Close()

	oci := contain.BashyOCI{
		Bin:          r.bin(),
		Image:        req.Image,
		Name:         req.Name,
		AllowNetwork: req.AllowNetwork,
		Hardened:     true,
		PullNever:    true,
		PassPATH:     true,
	}
	capSpec := "read,write,exec"
	effects := []string{"read", "write", "exec"}
	if req.AllowNetwork {
		capSpec = "read,write,exec,net"
		effects = []string{"read", "write", "exec", "net"}
	}
	res, runErr := contain.Run(ctx, contain.Spec{
		Dir:         req.WorkDir,
		Argv:        req.Argv,
		Level:       contain.LevelSandbox,
		OCI:         oci,
		Cap:         capSpec,
		Effects:     effects,
		EnvSet:      req.EnvSet,
		Timeout:     req.Timeout,
		MaxRSSBytes: req.MaxRSSBytes,
		MaxProcs:    req.MaxProcs,
		Stdout:      outFile,
		Stderr:      outFile,
	})
	rawOut, _ := os.ReadFile(outFile.Name())
	outStr := string(rawOut)
	if res.Limited != "" || ctx.Err() != nil {
		_ = r.Cleanup(context.Background(), req.Name)
	}
	if runErr != nil {
		return RunResult{ExitCode: res.ExitCode, Limited: res.Limited, Output: outStr}, runErr
	}
	// Exit 125 is podman / bashy oci's "engine refused / unavailable" status;
	// exit 127 with a "bashy oci:" diagnostic means the launcher/adapter itself
	// could not start.
	if res.ExitCode == 125 || (res.ExitCode == 127 && strings.Contains(outStr, "bashy oci:")) {
		return RunResult{ExitCode: res.ExitCode, Limited: res.Limited, Output: outStr},
			&contain.UnavailableError{
				Level:  contain.LevelSandbox,
				Reason: UnavailableFix(runtime.GOOS, firstErrorLine(outStr)),
			}
	}
	return RunResult{ExitCode: res.ExitCode, Limited: res.Limited, Output: outStr}, nil
}

// Cleanup forcibly removes a named container so timed-out runs leave nothing
// running inside the engine.
func (r BashyOCIRunner) Cleanup(ctx context.Context, name string) error {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return (contain.BashyOCI{Bin: r.bin(), Name: name}).Cleanup(cctx)
}

// PrepareEngine initializes the container engine (on macOS/Windows) and pulls
// the pinned build image after the user has explicitly confirmed the download.
func PrepareEngine(ctx context.Context, bin, image string, probe ProbeResult, out io.Writer) error {
	if strings.TrimSpace(bin) == "" {
		bin = selfbin.Resolve("")
	}
	if !probe.EngineReady {
		if artifact.IsSealed("") {
			return &contain.UnavailableError{
				Level:  contain.LevelSandbox,
				Reason: "container engine is not ready and sealed mode forbids downloads",
			}
		}
		if runtime.GOOS == "linux" {
			return &contain.UnavailableError{
				Level:  contain.LevelSandbox,
				Reason: UnavailableFix(runtime.GOOS, probe.Reason),
			}
		}
		// macOS / Windows: initialize and start bashy's podman machine once.
		if err := runVisible(ctx, out, bin, "podman", "machine", "inspect"); err != nil {
			if err := runVisible(ctx, out, bin, "podman", "machine", "init"); err != nil {
				return &contain.UnavailableError{
					Level:  contain.LevelSandbox,
					Reason: fmt.Sprintf("podman machine init failed: %v", err),
				}
			}
		}
		if err := runVisible(ctx, out, bin, "podman", "machine", "start"); err != nil {
			// Re-probe: start fails if already running.
			if err2 := runVisible(ctx, io.Discard, bin, "oci", "info"); err2 != nil {
				return &contain.UnavailableError{
					Level:  contain.LevelSandbox,
					Reason: fmt.Sprintf("podman machine start failed: %v", err),
				}
			}
		}
	}
	if !probe.ImageCached {
		if artifact.IsSealed("") {
			return &contain.UnavailableError{
				Level:  contain.LevelSandbox,
				Reason: fmt.Sprintf("build image %s is not cached locally and sealed mode forbids downloads", image),
			}
		}
		if err := runVisible(ctx, out, bin, "oci", "pull", image); err != nil {
			return &contain.UnavailableError{
				Level:  contain.LevelSandbox,
				Reason: fmt.Sprintf("failed to pull build image %s: %v", image, err),
			}
		}
	}
	return nil
}

func runVisible(ctx context.Context, out io.Writer, bin string, args ...string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdout = out
	cmd.Stderr = out
	return cmd.Run()
}

// EstimatedDownloadBytes returns the approximate one-time download size in
// bytes needed before a contained Node build can run on goos.
func EstimatedDownloadBytes(goos string, engineReady, imageCached bool) int64 {
	const (
		mb = 1 << 20
		// Measured: podman client + gvproxy + vfkit (~65 MB) + Fedora CoreOS VM (~894 MB)
		macEngineBytes = 960 * mb
		// Linux: podman-static (~40 MB), no VM
		linuxEngineBytes = 40 * mb
		// Windows: podman.exe (~25 MB) + Fedora WSL tarball (~600 MB)
		winEngineBytes = 625 * mb
		// node:22-slim compressed OCI layers
		nodeImageBytes = 70 * mb
	)
	var total int64
	if !engineReady {
		switch goos {
		case "darwin":
			total += macEngineBytes
		case "windows":
			total += winEngineBytes
		default:
			total += linuxEngineBytes
		}
	}
	if !imageCached {
		total += nodeImageBytes
	}
	return total
}

// DownloadSummary describes what will be downloaded and its approximate size.
func DownloadSummary(goos string, engineReady, imageCached bool) string {
	total := EstimatedDownloadBytes(goos, engineReady, imageCached)
	if total == 0 {
		return ""
	}
	var parts []string
	if !engineReady {
		switch goos {
		case "darwin":
			parts = append(parts, "podman + Linux VM (~960 MB)")
		case "windows":
			parts = append(parts, "podman + WSL VM (~625 MB)")
		default:
			parts = append(parts, "podman-static (~40 MB)")
		}
	}
	if !imageCached {
		parts = append(parts, "Node 22 build image (~70 MB)")
	}
	sizeStr := fmt.Sprintf("~%d MB", total/(1<<20))
	if total >= 1000*(1<<20) {
		sizeStr = fmt.Sprintf("~%.2f GB", float64(total)/float64(1<<30))
	}
	return fmt.Sprintf("%s one-time download (%s)", sizeStr, strings.Join(parts, " + "))
}

// UnavailableFix produces a clear, actionable refusal explaining how to enable
// container containment on goos.
func UnavailableFix(goos, detail string) string {
	var fix string
	switch goos {
	case "darwin", "windows":
		fix = "run `bashy podman machine init && bashy podman machine start` (or re-run with `--yes`)"
	default:
		fix = "ensure rootless podman works (`bashy oci info`; on Ubuntu 24.04+ check kernel.apparmor_restrict_unprivileged_userns)"
	}
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return "container containment (bashy oci) is unavailable — " + fix
	}
	return fmt.Sprintf("container containment (bashy oci) is unavailable (%s) — %s", detail, fix)
}

func normalizeArch(a string) string {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	default:
		return strings.ToLower(strings.TrimSpace(a))
	}
}

// IsSecretEnvFile reports whether filename is a dotenv file (.env or .env.*)
// that must never enter a contained build tree.
func IsSecretEnvFile(filename string) bool {
	base := strings.ToLower(filepath.Base(filename))
	return base == ".env" || strings.HasPrefix(base, ".env.")
}

// ValidateLockfile verifies that package-lock.json is valid JSON and that every
// resolved package URL uses https on registry.npmjs.org (no http, git, file,
// link, or third-party hosts).
func ValidateLockfile(lockBytes []byte) error {
	if len(bytes.TrimSpace(lockBytes)) == 0 {
		return errors.New("package-lock.json is empty")
	}
	var doc struct {
		LockfileVersion int `json:"lockfileVersion"`
		Packages        map[string]struct {
			Resolved string `json:"resolved"`
			Version  string `json:"version"`
			Link     bool   `json:"link"`
		} `json:"packages"`
		Dependencies map[string]json.RawMessage `json:"dependencies"`
	}
	if err := json.Unmarshal(lockBytes, &doc); err != nil {
		return fmt.Errorf("package-lock.json is invalid JSON: %w", err)
	}
	if doc.LockfileVersion == 0 && len(doc.Packages) == 0 && len(doc.Dependencies) == 0 {
		return errors.New("package-lock.json has no lockfileVersion or dependency entries")
	}
	for pkgPath, entry := range doc.Packages {
		if pkgPath == "" {
			continue // root package entry
		}
		if entry.Link {
			return fmt.Errorf("package-lock.json entry %q uses a local link, which is refused; use npm registry packages only", pkgPath)
		}
		if err := validateResolved(pkgPath, entry.Resolved, entry.Version); err != nil {
			return err
		}
	}
	if err := validateV1Deps(doc.Dependencies); err != nil {
		return err
	}
	return nil
}

func validateV1Deps(deps map[string]json.RawMessage) error {
	for name, raw := range deps {
		var entry struct {
			Resolved     string                     `json:"resolved"`
			Version      string                     `json:"version"`
			Dependencies map[string]json.RawMessage `json:"dependencies"`
		}
		if err := json.Unmarshal(raw, &entry); err != nil {
			return fmt.Errorf("package-lock.json dependency %q: %w", name, err)
		}
		if err := validateResolved(name, entry.Resolved, entry.Version); err != nil {
			return err
		}
		if len(entry.Dependencies) > 0 {
			if err := validateV1Deps(entry.Dependencies); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateResolved(pkg, resolved, version string) error {
	r := strings.TrimSpace(resolved)
	if r == "" {
		// Refuse non-registry specifiers embedded in version (file:, git+, github:, http:, https:).
		v := strings.ToLower(strings.TrimSpace(version))
		for _, bad := range []string{"file:", "git:", "git+", "http:", "https:", "github:", "link:", "workspace:"} {
			if strings.HasPrefix(v, bad) {
				return fmt.Errorf("package-lock.json entry %q has non-registry version %q; only https://registry.npmjs.org packages are allowed", pkg, version)
			}
		}
		return nil
	}
	u, err := url.Parse(r)
	if err != nil {
		return fmt.Errorf("package-lock.json entry %q has invalid resolved URL %q: %w", pkg, resolved, err)
	}
	if u.Scheme != "https" || !strings.EqualFold(u.Host, "registry.npmjs.org") || u.User != nil || u.Path == "" || u.Path == "/" {
		return fmt.Errorf("package-lock.json entry %q resolved URL %q is not https on registry.npmjs.org", pkg, resolved)
	}
	return nil
}

// CacheKey computes the dependency cache key from lockfile content, container
// architecture, and pinned image digest.
func CacheKey(lockBytes []byte, arch, imageDigest string) string {
	lockSum := sha256.Sum256(lockBytes)
	h := sha256.New()
	fmt.Fprintf(h, "nodebuild-cache-v1\n%x\n%s\n%s\n", lockSum, normalizeArch(arch), strings.TrimSpace(imageDigest))
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// Spec configures one contained Node/Vite build. Both `bashy app run` and
// `shape verify` call Build with this spec.
type Spec struct {
	// SrcDir is the app source tree (extracted revision or isolated clone).
	SrcDir string
	// CacheRoot holds lockfile-keyed node_modules caches (<home>/shape-cache/npm-deps).
	// If empty, dependencies are not cached across builds.
	CacheRoot string
	// OutDir, when non-empty, receives an atomic copy of the built dist/ output
	// (regular files only; symlinks refused).
	OutDir string
	// BaseBuildScript, when non-empty (shape verify), replaces scripts.build in
	// the ephemeral work tree so a candidate cannot weaken its build script.
	BaseBuildScript string
	// ViteBase, when non-empty (e.g. "./" for webconsole/app run), passes
	// `-- --base <ViteBase>` to `npm run build`.
	ViteBase string
	// AllowInstall allows Phase 1 (`npm ci --ignore-scripts`) on a cache miss.
	// False refuses on cache miss (used when downloads are disallowed).
	AllowInstall bool
	// AppName, when non-empty, names the app in the plain-words hint when the
	// build image is not cached locally (`bashy app run <AppName>`).
	AppName string
	// Image overrides DefaultImage / $BASHY_NODE_BUILD_IMAGE (must be @sha256:...).
	Image string
	// Runner executes the hardened containers; nil uses DefaultRunner().
	Runner Runner
	// Limits; zero values use DefaultTimeout / DefaultMaxRSS / DefaultMaxProcs.
	Timeout     time.Duration
	MaxRSSBytes uint64
	MaxProcs    int
}

// Result describes a successful contained build.
type Result struct {
	CacheKey    string
	CacheHit    bool
	OutDir      string
	BuildOutput string
}

// Build validates inputs, verifies container containment, resolves or installs
// dependencies in Phase 1, and runs the offline Vite/npm build in Phase 2.
func Build(ctx context.Context, s Spec) (Result, error) {
	if strings.TrimSpace(s.SrcDir) == "" {
		return Result{}, errors.New("nodebuild: SrcDir is required")
	}
	pkgPath := filepath.Join(s.SrcDir, "package.json")
	lockPath := filepath.Join(s.SrcDir, "package-lock.json")
	if err := requireRegularFile(pkgPath, "package.json"); err != nil {
		return Result{}, err
	}
	if err := requireRegularFile(lockPath, "package-lock.json"); err != nil {
		return Result{}, fmt.Errorf("%w (first version requires npm with package-lock.json)", err)
	}
	pkgBytes, err := os.ReadFile(pkgPath)
	if err != nil {
		return Result{}, fmt.Errorf("nodebuild: read package.json: %w", err)
	}
	if !hasBuildScript(pkgBytes) && s.BaseBuildScript == "" {
		return Result{}, errors.New("nodebuild: package.json has no scripts.build")
	}
	lockBytes, err := os.ReadFile(lockPath)
	if err != nil {
		return Result{}, fmt.Errorf("nodebuild: read package-lock.json: %w", err)
	}
	if err := ValidateLockfile(lockBytes); err != nil {
		return Result{}, fmt.Errorf("nodebuild: %w", err)
	}

	image, imageDigest, err := ResolveImage(s.Image)
	if err != nil {
		return Result{}, err
	}
	runner := s.Runner
	if runner == nil {
		runner = DefaultRunner()
	}
	probe, err := runner.Probe(ctx, image)
	if err != nil {
		return Result{}, &contain.UnavailableError{
			Level:  contain.LevelSandbox,
			Reason: UnavailableFix(runtime.GOOS, err.Error()),
		}
	}
	if !probe.EngineReady {
		return Result{}, &contain.UnavailableError{
			Level:  contain.LevelSandbox,
			Reason: UnavailableFix(runtime.GOOS, probe.Reason),
		}
	}
	if !probe.ImageCached {
		if artifact.IsSealed("") {
			return Result{}, &contain.UnavailableError{
				Level:  contain.LevelSandbox,
				Reason: fmt.Sprintf("build image %s is not cached locally and sealed mode forbids network pulls", image),
			}
		}
		return Result{}, &ImageNotCachedError{
			Image: image,
			App:   s.AppName,
		}
	}

	timeout := s.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	maxRSS := s.MaxRSSBytes
	if maxRSS == 0 {
		maxRSS = DefaultMaxRSS
	}
	maxProcs := s.MaxProcs
	if maxProcs == 0 {
		maxProcs = DefaultMaxProcs
	}

	cacheKey := CacheKey(lockBytes, probe.Arch, imageDigest)
	var cachedModules string
	if strings.TrimSpace(s.CacheRoot) != "" {
		cachedModules = filepath.Join(s.CacheRoot, cacheKey, "node_modules")
	}

	// Ephemeral per-build root (never shares mutable state with other builds).
	tmpRoot, err := os.MkdirTemp("", "nodebuild-work-")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(tmpRoot)

	installEnv := map[string]string{
		"PATH":                       containerSafePATH,
		"HOME":                       "/tmp",
		"TMPDIR":                     "/tmp",
		"CI":                         "true",
		"npm_config_cache":           "/tmp/.npm",
		"npm_config_update_notifier": "false",
	}
	buildEnv := map[string]string{
		"PATH":                       containerSafePATH,
		"HOME":                       "/tmp",
		"TMPDIR":                     "/tmp",
		"NODE_ENV":                   "production",
		"CI":                         "true",
		"npm_config_cache":           "/tmp/.npm",
		"npm_config_update_notifier": "false",
	}

	cacheHit := false
	var readyModules string
	if cachedModules != "" && dirExists(cachedModules) {
		cacheHit = true
		readyModules = cachedModules
	} else {
		if !s.AllowInstall {
			return Result{}, fmt.Errorf("nodebuild: dependencies for lockfile %s are not cached and install is disallowed; run `bashy app run` or populate the dependency cache first", cacheKey[:12])
		}
		if artifact.IsSealed("") {
			return Result{}, errors.New("nodebuild: dependency install requires network, which sealed mode forbids")
		}
		// Phase 1: mount ONLY package.json and package-lock.json (never app
		// source, vite.config.*, or .env*).
		installDir := filepath.Join(tmpRoot, "install")
		if err := os.MkdirAll(installDir, 0o755); err != nil {
			return Result{}, err
		}
		if err := os.WriteFile(filepath.Join(installDir, "package.json"), pkgBytes, 0o644); err != nil {
			return Result{}, err
		}
		if err := os.WriteFile(filepath.Join(installDir, "package-lock.json"), lockBytes, 0o644); err != nil {
			return Result{}, err
		}
		installName := "bashy-nodebuild-install-" + randHex(6)
		installRes, err := runner.Run(ctx, RunRequest{
			Phase:        "install",
			WorkDir:      installDir,
			Argv:         []string{"npm", "ci", "--ignore-scripts", "--include=dev", "--no-audit", "--no-fund"},
			EnvSet:       installEnv,
			Image:        image,
			AllowNetwork: true,
			Name:         installName,
			Timeout:      timeout,
			MaxRSSBytes:  maxRSS,
			MaxProcs:     maxProcs,
		})
		if err != nil {
			return Result{}, err
		}
		if installRes.Limited != "" {
			_ = runner.Cleanup(context.Background(), installName)
			return Result{}, fmt.Errorf("nodebuild: `npm ci --ignore-scripts` stopped by %s limit", installRes.Limited)
		}
		if installRes.ExitCode != 0 {
			return Result{}, fmt.Errorf("nodebuild: `npm ci --ignore-scripts` failed (exit %d): %s", installRes.ExitCode, firstErrorLine(installRes.Output))
		}
		installed := filepath.Join(installDir, "node_modules")
		if !dirExists(installed) {
			// A lockfile with zero dependencies may not create node_modules.
			if err := os.MkdirAll(installed, 0o755); err != nil {
				return Result{}, err
			}
		}
		if cachedModules != "" {
			if err := persistCacheDir(installed, cachedModules); err != nil {
				return Result{}, fmt.Errorf("nodebuild: store dependency cache: %w", err)
			}
			readyModules = cachedModules
		} else {
			readyModules = installed
		}
	}

	// Phase 2: prepare clean, sanitized workdir (no .env*, no symlinks, no
	// candidate node_modules) and copy cached node_modules in so the build
	// container never mounts or mutates the shared cache.
	buildDir := filepath.Join(tmpRoot, "build")
	if err := SanitizeTree(s.SrcDir, buildDir); err != nil {
		return Result{}, fmt.Errorf("nodebuild: prepare build tree: %w", err)
	}
	if s.BaseBuildScript != "" {
		if err := setBuildScript(buildDir, s.BaseBuildScript); err != nil {
			return Result{}, fmt.Errorf("nodebuild: freeze build script: %w", err)
		}
	}
	if err := copyDirSafe(readyModules, filepath.Join(buildDir, "node_modules"), true); err != nil {
		return Result{}, fmt.Errorf("nodebuild: stage node_modules: %w", err)
	}

	buildArgv := []string{"npm", "run", "build"}
	if strings.TrimSpace(s.ViteBase) != "" {
		buildArgv = append(buildArgv, "--", "--base", s.ViteBase)
	}
	buildName := "bashy-nodebuild-build-" + randHex(6)
	buildRes, err := runner.Run(ctx, RunRequest{
		Phase:        "build",
		WorkDir:      buildDir,
		Argv:         buildArgv,
		EnvSet:       buildEnv,
		Image:        image,
		AllowNetwork: false, // strictly offline (--network=none)
		Name:         buildName,
		Timeout:      timeout,
		MaxRSSBytes:  maxRSS,
		MaxProcs:     maxProcs,
	})
	if err != nil {
		return Result{}, err
	}
	if buildRes.Limited != "" {
		_ = runner.Cleanup(context.Background(), buildName)
		return Result{}, fmt.Errorf("nodebuild: `npm run build` stopped by %s limit", buildRes.Limited)
	}
	if buildRes.ExitCode != 0 {
		return Result{}, fmt.Errorf("nodebuild: `npm run build` failed (exit %d): %s", buildRes.ExitCode, firstErrorLine(buildRes.Output))
	}

	if strings.TrimSpace(s.OutDir) != "" {
		srcDist := filepath.Join(buildDir, "dist")
		if !dirExists(srcDist) {
			return Result{}, errors.New("nodebuild: build succeeded but produced no dist/ directory")
		}
		if err := copyDistAtomic(srcDist, s.OutDir); err != nil {
			return Result{}, fmt.Errorf("nodebuild: export dist: %w", err)
		}
	}

	return Result{
		CacheKey:    cacheKey,
		CacheHit:    cacheHit,
		OutDir:      s.OutDir,
		BuildOutput: buildRes.Output,
	}, nil
}

// SanitizeTree copies regular files from srcDir into dstDir, excluding .git,
// node_modules, symlinks, and .env* secret files.
func SanitizeTree(srcDir, dstDir string) error {
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	return filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == "node_modules" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dstDir, rel), 0o755)
		}
		if IsSecretEnvFile(name) {
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil // skip symlinks, sockets, devices
		}
		return copyFile(p, filepath.Join(dstDir, rel), info.Mode().Perm())
	})
}

func requireRegularFile(path, label string) error {
	st, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("nodebuild: %s not found", label)
		}
		return fmt.Errorf("nodebuild: stat %s: %w", label, err)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("nodebuild: %s must be a regular file (symlinks are refused)", label)
	}
	return nil
}

func hasBuildScript(pkgBytes []byte) bool {
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(pkgBytes, &pkg); err != nil {
		return false
	}
	return strings.TrimSpace(pkg.Scripts["build"]) != ""
}

func setBuildScript(dir, script string) error {
	path := filepath.Join(dir, "package.json")
	doc := map[string]any{}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return err
	}
	scripts, _ := doc["scripts"].(map[string]any)
	if scripts == nil {
		scripts = map[string]any{}
	}
	scripts["build"] = script
	doc["scripts"] = scripts
	out, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// persistCacheDir publishes installed node_modules atomically into cachePath so
// concurrent or interrupted runs never leave a partial cache entry.
func persistCacheDir(src, cachePath string) error {
	parent := filepath.Dir(cachePath)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".stage-*")
	if err != nil {
		return err
	}
	if err := copyDirSafe(src, stage, true); err != nil {
		_ = os.RemoveAll(stage)
		return err
	}
	if err := os.Rename(stage, cachePath); err != nil {
		_ = os.RemoveAll(stage)
		if dirExists(cachePath) {
			return nil // another process populated the same immutable cache key
		}
		return err
	}
	return nil
}

// copyDistAtomic copies built dist/ regular files into outDir atomically.
// Symlinks inside dist/ are refused so a hostile build cannot plant links to
// host files for the web server to serve.
func copyDistAtomic(srcDist, outDir string) error {
	parent := filepath.Dir(outDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".dist-*")
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(stage)
		}
	}()
	if err := copyDirSafe(srcDist, stage, false); err != nil {
		return err
	}
	_ = os.RemoveAll(outDir)
	if err := os.Rename(stage, outDir); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// copyDirSafe copies a directory tree. When allowInternalSymlinks is true
// (needed for node_modules/.bin shims), relative symlinks that stay inside src
// are preserved; absolute or escaping symlinks are refused. When false (for
// dist/ output), ALL symlinks are refused.
func copyDirSafe(src, dst string, allowInternalSymlinks bool) error {
	absSrc, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	return filepath.WalkDir(absSrc, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(absSrc, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			if !allowInternalSymlinks {
				return fmt.Errorf("symlink %q refused in build output", filepath.ToSlash(rel))
			}
			linkTarget, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if filepath.IsAbs(linkTarget) {
				return fmt.Errorf("absolute symlink %q -> %q refused", filepath.ToSlash(rel), linkTarget)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(p), linkTarget))
			checkRel, err := filepath.Rel(absSrc, resolved)
			if err != nil || checkRel == ".." || strings.HasPrefix(checkRel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("escaping symlink %q -> %q refused", filepath.ToSlash(rel), linkTarget)
			}
			return os.Symlink(linkTarget, target)
		case info.IsDir():
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		case info.Mode().IsRegular():
			return copyFile(p, target, info.Mode().Perm())
		default:
			return fmt.Errorf("unsupported file type at %q", filepath.ToSlash(rel))
		}
	})
}

func copyFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var errLineRe = regexp.MustCompile(`(?i)error|not found|cannot|failed|refused|denied|enoent|eacces|econn|enetunreach|ehostunreach|out of memory|killed`)

func firstErrorLine(out string) string {
	fallback := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ">") {
			continue
		}
		if errLineRe.MatchString(line) {
			return line
		}
		if fallback == "" {
			fallback = line
		}
	}
	if fallback == "" {
		return "no output"
	}
	return fallback
}
