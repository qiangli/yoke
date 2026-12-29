package fleet

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/qiangli/yoke/pkg/binmgr"

	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
)

// A MANAGED INSTALL — operator decision D12 (2026-10-09, "bashy is all you
// need"): the agent CLIs the fleet drives are pinned, binmgr-managed tools, the
// same way bashy already manages go, node, uv, ollama and the rest. The tool
// recipe (github.com/dhnt/fleet tools/<tool>.yaml) names the vendor's OWN
// published artifact per platform — a GitHub release asset, a vendor download
// URL, an npm platform package tarball — with its version and digest, and the
// launcher resolves it on first use into the bashy cache. Nothing is vendored
// into this repo: download + exec of the vendor's artifact, under the vendor's
// licence, which the recipe records.
//
// Why a pin and not "whatever is on PATH": the fleet benchmarks tool:model
// bindings against each other, and a CLI that silently moved from one version
// to another makes every measurement incomparable (the Homebrew opencode
// 1.18.30 build that failed every run with "Unexpected server error" while
// exiting 0 is the story this shipped under). So a managed recipe is the ONLY
// binary a launch uses: when the pin cannot be resolved the launch fails with
// that reason, it never falls through to an unpinned PATH or Homebrew copy.
// A PATH/Homebrew binary stays available as an EXPLICIT override — the
// per-tool BASHY_TOOL_BINARY_<NAME> environment variable, or a `cli.binary:`
// path (with a separator) in an operator overlay — never as a fallback.
//
// Self-update is switched off through the recipe's `env:` (DISABLE_AUTOUPDATER,
// OPENCODE_DISABLE_AUTOUPDATE, …): a tool that updates itself in place
// un-pins itself, and a pinned cache path must stay the bytes its digest named.

// ErrUnsignedServiceBuild is the refusal for a service whose binary is not a
// verified bashy-signed build.
var ErrUnsignedServiceBuild = errors.New("bashy only runs bashy-signed server builds")

// Unverified reports a service pin without a Sigstore identity.
func UnverifiedManaged(m *ToolManaged) bool { return m != nil && m.Service && m.Sigstore == nil }

// ServiceBuildCheck refuses a tool that may not run as a server: a managed
// pin must exist and declare Sigstore. Nil means binmgr will only ever
// install a build signed by the pinned identity.
func ServiceBuildCheck(t Tool) error {
	m := t.CLI.Managed
	switch {
	case m == nil:
		return fmt.Errorf("%w: tool %q has no managed pin to verify", ErrUnsignedServiceBuild, t.Name)
	case m.Sigstore == nil:
		return fmt.Errorf("%w: tool %q pin %s declares no sigstore identity (unverified)", ErrUnsignedServiceBuild, t.Name, m.Version)
	}
	return m.Validate(t.Name)
}

func validateSigstore(s *ToolSigstore, bad func(string, ...any), assets int) {
	id := strings.TrimSpace(s.Identity)
	if !strings.HasPrefix(id, "https://github.com/") || !strings.Contains(id, "/.github/workflows/") || !strings.Contains(id, "@refs/") {
		bad("sigstore identity %q is not an exact GitHub Actions workflow ref (https://github.com/OWNER/REPO/.github/workflows/FILE@refs/...)", s.Identity)
	}
	if strings.TrimSpace(s.Issuer) != binmgr.GitHubActionsIssuer {
		bad("sigstore issuer %q, want %s", s.Issuer, binmgr.GitHubActionsIssuer)
	}
	b := strings.TrimSpace(s.Bundle)
	switch {
	case b == "", strings.HasPrefix(b, "."):
	case strings.HasPrefix(strings.ToLower(b), "https://"):
		if assets > 1 && !strings.Contains(b, "{asset}") {
			bad("sigstore bundle %q names one bundle for %d assets; use {asset} or a suffix", b, assets)
		}
	default:
		bad("sigstore bundle %q is neither an https URL nor an asset-URL suffix", b)
	}
}

// bundleFor renders the bundle location for one expanded asset URL.
func sigstoreBundleFor(s *ToolSigstore, assetURL, version string) string {
	b := strings.TrimSpace(s.Bundle)
	switch {
	case b == "":
		return assetURL + binmgr.DefaultBundleSuffix
	case strings.HasPrefix(b, "."):
		return assetURL + b
	}
	b = strings.ReplaceAll(b, "{version}", version)
	return strings.ReplaceAll(b, "{asset}", assetURL[strings.LastIndex(assetURL, "/")+1:])
}

var (
	hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hexSHA512 = regexp.MustCompile(`^[0-9a-f]{128}$`)
	gooses    = []string{"darwin", "linux", "windows", "freebsd", "openbsd", "netbsd", "android"}
)

// ToolBinaryOverrideEnv is the per-tool environment variable that names an
// explicit binary to launch INSTEAD of the managed install — the operator's
// PATH or Homebrew copy, chosen out loud. BASHY_TOOL_BINARY_OPENCODE for
// opencode, BASHY_TOOL_BINARY_KIMI_CODE for kimi-code.
func ToolBinaryOverrideEnv(tool string) string {
	s := strings.ToUpper(strings.TrimSpace(tool))
	s = strings.NewReplacer("-", "_", ".", "_", "/", "_").Replace(s)
	return "BASHY_TOOL_BINARY_" + s
}

// Validate checks a managed block is complete enough to be a pin: a version,
// a licence, and for every platform a URL plus exactly one well-formed digest.
// A recipe that fails here is reported by Catalog.Tools and REFUSED at launch;
// it never degrades to an unpinned binary.
func ValidateManaged(m *ToolManaged, tool string) error {
	if m == nil {
		return nil
	}
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("fleet: tool %q managed install: "+format, append([]any{tool}, a...)...))
	}
	v := strings.TrimSpace(m.Version)
	switch v {
	case "":
		bad("version is required")
	case "latest", "stable", "main", "master":
		bad("version %q is not a pin", v)
	}
	if strings.TrimSpace(m.License) == "" {
		bad("license is required (the vendor's licence or terms for the downloaded artifact)")
	}
	if sums := strings.TrimSpace(m.Checksums); sums != "" {
		if !strings.HasPrefix(strings.ToLower(sums), "https://") {
			bad("checksums URL must be https (%s)", sums)
		}
		if !strings.Contains(sums, "{version}") {
			bad("checksums URL must contain {version}")
		}
	}
	for _, kv := range m.Env {
		if !corefleet.IsEnvAssignment(kv) {
			bad("env entry %q is not KEY=VALUE", kv)
		}
	}
	if len(m.Assets) == 0 {
		bad("no assets")
	}
	if m.Sigstore != nil {
		validateSigstore(m.Sigstore, bad, len(m.Assets))
	}
	keys := make([]string, 0, len(m.Assets))
	for k := range m.Assets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a := m.Assets[k]
		goos, goarch, ok := strings.Cut(k, "/")
		if !ok || !contains(gooses, goos) || !corefleet.IsCommandArch(goarch) {
			bad("asset key %q is not goos/goarch", k)
		}
		if strings.TrimSpace(a.URL) == "" {
			bad("asset %s has no url", k)
		} else if u := strings.ToLower(a.URL); !strings.HasPrefix(u, "https://") {
			bad("asset %s url must be https (%s)", k, a.URL)
		}
		s256, s512 := strings.ToLower(strings.TrimSpace(a.SHA256)), strings.ToLower(strings.TrimSpace(a.SHA512))
		switch {
		case s256 == "" && s512 == "":
			bad("asset %s has no digest; a pin without a digest is not a pin", k)
		case s256 != "" && s512 != "":
			bad("asset %s declares both sha256 and sha512; keep the one the vendor publishes", k)
		case s256 != "" && !hexSHA256.MatchString(s256):
			bad("asset %s sha256 is not 64 hex chars", k)
		case s512 != "" && !hexSHA512.MatchString(s512):
			bad("asset %s sha512 is not 128 hex chars", k)
		}
		if m.Sigstore != nil && s256 == "" {
			bad("asset %s is signed but has no sha256; the bundle digest is checked against it", k)
		}
		if a.Tree && strings.TrimSpace(a.Entrypoint) == "" {
			bad("asset %s is a tree without an entrypoint", k)
		}
		if !a.Tree && strings.TrimSpace(a.Entrypoint) != "" {
			bad("asset %s names an entrypoint but is not a tree (use member)", k)
		}
	}
	return errors.Join(errs...)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// managedBinaryName is the cache key and on-disk basename of the managed
// executable: the recipe's bare binary name (kimi for kimi-code), else the
// tool name.
func managedBinaryName(t Tool) string {
	b := strings.TrimSpace(t.CLI.Binary)
	if b != "" && !isPathLike(b) {
		return b
	}
	return t.Name
}

// BinmgrTool renders the managed block as the binmgr declaration Ensure
// consumes, for every platform the recipe carries. Platform selection and
// the no-asset error happen in binmgr for the running platform.
func BinmgrTool(t Tool) (binmgr.Tool, error) {
	m := t.CLI.Managed
	if m == nil {
		return binmgr.Tool{}, fmt.Errorf("fleet: tool %q has no managed install", t.Name)
	}
	if err := m.Validate(t.Name); err != nil {
		return binmgr.Tool{}, err
	}
	version := strings.TrimSpace(m.Version)
	out := binmgr.Tool{Name: managedBinaryName(t), Version: version, Assets: map[string]binmgr.Asset{}}
	if s := m.Sigstore; s != nil {
		out.Sigstore = &binmgr.Sigstore{Identity: strings.TrimSpace(s.Identity), Issuer: strings.TrimSpace(s.Issuer)}
	}
	for k, a := range m.Assets {
		u := strings.ReplaceAll(strings.TrimSpace(a.URL), "{version}", version)
		var bundle string
		if m.Sigstore != nil {
			bundle = sigstoreBundleFor(m.Sigstore, u, version)
		}
		out.Assets[k] = binmgr.Asset{
			SigstoreBundle: bundle,
			URL:            u,
			SHA256:         strings.ToLower(strings.TrimSpace(a.SHA256)),
			SHA512:         strings.ToLower(strings.TrimSpace(a.SHA512)),
			Binary:         strings.ReplaceAll(strings.TrimSpace(a.Member), "{version}", version),
			Tree:           a.Tree,
			Entrypoint:     strings.ReplaceAll(strings.TrimSpace(a.Entrypoint), "{version}", version),
		}
	}
	return out, nil
}

// ManagedOverride reports the explicit binary an operator chose INSTEAD of
// the managed install: the BASHY_TOOL_BINARY_<NAME> variable, or a
// `cli.binary:` that is a path rather than a bare name. getenv is os.Getenv
// in production. ("", false) means the managed install is in force.
func ManagedOverride(t Tool, getenv func(string) string) (string, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if p := strings.TrimSpace(getenv(ToolBinaryOverrideEnv(t.Name))); p != "" {
		return p, true
	}
	if b := strings.TrimSpace(t.CLI.Binary); isPathLike(b) {
		return b, true
	}
	return "", false
}

// ManagedBinaryPath is the cache path the managed install resolves to on this
// platform — what a launcher puts in argv[0] — computed without network. It
// is the SAME path whether or not the pin is installed yet; Cached says which.
func ManagedBinaryPath(t Tool) (string, error) {
	bt, err := BinmgrTool(t)
	if err != nil {
		return "", err
	}
	p, err := binmgr.InstallPath(bt)
	if err != nil {
		return "", fmt.Errorf("fleet: tool %q managed install %s: %w", t.Name, bt.Version, err)
	}
	return p, nil
}

// ManagedCached reports the installed pin, with no network.
func ManagedCached(t Tool) (string, bool) {
	bt, err := BinmgrTool(t)
	if err != nil {
		return "", false
	}
	return binmgr.Cached(bt)
}

type ToolManaged = corefleet.ToolManaged

type ToolSigstore = corefleet.ToolSigstore

type ToolManagedAsset = corefleet.ToolManagedAsset
