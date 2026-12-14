package binmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
)

// githubAPI is the GitHub REST base (overridable in tests).
var githubAPI = "https://api.github.com"

// GitHubSpec locates a tool's binary on GitHub releases: given a repo + version,
// ResolveGitHub picks the asset for the current platform and resolves its sha256
// (a per-asset .sha256 sidecar, or a checksums file in the release). Reusable for
// every tool that ships GitHub releases (Gitea, Zot, SeaweedFS, Kopia, …).
//
// Note on trust: a checksum resolved from the release is a transit-integrity
// check, not a defense against a tampered release — the sidecar lives next to
// the artifact and moves with it. For real supply-chain integrity, pin the
// digest in pins.go, where the trust root is this repo's reviewed history rather
// than the downloaded release. See Ensure and pins.go.
type GitHubSpec struct {
	// RequireArchive needs retained archive metadata; a legacy extracted binary alone is insufficient.
	RequireArchive bool
	// Name is the logical tool name — the cache key and the cached binary name.
	Name string
	// Repo is "owner/repo" (e.g. "go-gitea/gitea").
	Repo string
	// Version is a release tag (e.g. "v1.26.1"); "" or "latest" = latest release.
	Version string
	// VersionPrefix is removed from a release tag before the version is returned
	// and added to an explicit Version for the GitHub tag lookup. Codex, for
	// example, publishes rust-v0.177.4 while its managed version is 0.177.4.
	VersionPrefix string
	// AssetName selects one exact release asset after {version} expansion. It is
	// used by managed-tool recipes, whose current platform URL already names the
	// vendor artifact and must not drift to a similarly named sibling.
	AssetName string
	// ChecksumsURL is the vendor checksum-list template. When set, ResolveGitHub
	// accepts no digest from a sidecar or GitHub metadata; the named list must
	// contain the selected asset. {version} expands to the normalized version.
	ChecksumsURL string
	// Member is the executable's path within a .tar.gz/.zip asset; "" means the
	// matched asset is the raw binary (Gitea, Zot).
	Member string
	// Tree requests whole-archive extraction (Asset.Tree) instead of pulling a
	// single Member: the matched .tar.gz/.zip is unpacked in full, for tools that
	// need their sibling layout to run (e.g. ollama + its ggml runner libs).
	// Requires Entrypoint; Member is ignored.
	Tree bool
	// Entrypoint is the executable's slash path within the extracted tree (e.g.
	// "ollama"); required when Tree is set.
	Entrypoint string
	// AssetMatch overrides the default platform matcher for tools whose asset
	// names don't carry the standard os/arch tokens.
	AssetMatch func(assetName, goos, goarch string) bool
}

type ghAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	// Digest is GitHub's SHA-256 for this exact release asset. Unlike parsing
	// a release-wide checksum list, this cannot accidentally select a sibling
	// variant with a similar filename.
	Digest string `json:"digest"`
}

type ghRelease struct {
	TagName string    `json:"tag_name"`
	Assets  []ghAsset `json:"assets"`
}

// ResolveGitHub turns a GitHubSpec into a Tool for the current platform, ready to
// pass to Ensure/Start.
func ResolveGitHub(ctx context.Context, spec GitHubSpec) (Tool, error) {
	if spec.Name == "" || spec.Repo == "" {
		return Tool{}, fmt.Errorf("binmgr: github spec needs name and repo")
	}
	// A local executable cannot establish the newest release or its vendor digest.
	if spec.ChecksumsURL == "" {
		if cached, ok := cachedGitHubTool(spec); ok {
			return cached, nil
		}
	}
	if Offline() {
		return Tool{}, offlineMissing(spec.Name, spec.Version)
	}
	lookupVersion := spec.Version
	if lookupVersion != "" && lookupVersion != "latest" && spec.VersionPrefix != "" && !strings.HasPrefix(lookupVersion, spec.VersionPrefix) {
		lookupVersion = spec.VersionPrefix + lookupVersion
	}
	rel, err := fetchRelease(ctx, spec.Repo, lookupVersion)
	if err != nil {
		return Tool{}, err
	}
	goos, goarch := splitPlatform(Platform())
	match := spec.AssetMatch
	if match == nil {
		match = defaultAssetMatch
	}
	if spec.Tree && spec.Entrypoint == "" {
		return Tool{}, fmt.Errorf("binmgr: %s: Tree spec needs an Entrypoint", spec.Repo)
	}
	version := strings.TrimPrefix(rel.TagName, spec.VersionPrefix)
	if spec.ChecksumsURL != "" && (!strings.HasPrefix(rel.TagName, spec.VersionPrefix) || !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]*$`).MatchString(version) || (lookupVersion != "" && lookupVersion != "latest" && rel.TagName != lookupVersion)) {
		return Tool{}, fmt.Errorf("binmgr: unexpected release tag %q for %s", rel.TagName, spec.Repo)
	}
	exactAsset := strings.ReplaceAll(spec.AssetName, "{version}", version)
	var asset ghAsset
	for _, a := range rel.Assets {
		if !assetUsable(a.Name, spec.Member, spec.Tree) {
			continue
		}
		if (exactAsset != "" && a.Name == exactAsset) || (exactAsset == "" && match(a.Name, goos, goarch)) {
			asset = a
			break
		}
	}
	if asset.URL == "" {
		return Tool{}, fmt.Errorf("binmgr: %s %s has no asset for %s", spec.Repo, rel.TagName, Platform())
	}
	sha, md5sum := "", ""
	if spec.ChecksumsURL != "" {
		checksumURL := strings.ReplaceAll(spec.ChecksumsURL, "{version}", version)
		body, fetchErr := httpGetBody(ctx, checksumURL, "")
		if fetchErr != nil {
			return Tool{}, fmt.Errorf("binmgr: fetch checksums %s: %w", checksumURL, fetchErr)
		}
		// A similarly named sidecar or duplicate is not evidence for this asset.
		for line := range strings.SplitSeq(string(body), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 || strings.TrimPrefix(strings.TrimPrefix(fields[1], "*"), "./") != asset.Name {
				continue
			}
			if sha != "" || len(fields[0]) != 64 || !hex64.MatchString(fields[0]) {
				return Tool{}, fmt.Errorf("binmgr: ambiguous or malformed checksum for %s", asset.Name)
			}
			sha = strings.ToLower(fields[0])
		}
		if sha == "" {
			return Tool{}, fmt.Errorf("binmgr: checksum list %s has no sha256 for %s", checksumURL, asset.Name)
		}
	} else {
		sha = githubAssetSHA256(asset.Digest)
	}
	if sha == "" {
		sha, md5sum, err = resolveChecksum(ctx, rel, asset)
		if err != nil {
			return Tool{}, err
		}
	}
	tool := Tool{
		Name:    spec.Name,
		Version: version,
		Assets: map[string]Asset{
			Platform(): {URL: asset.URL, SHA256: sha, MD5: md5sum, Binary: spec.Member, Tree: spec.Tree, Entrypoint: spec.Entrypoint},
		},
	}
	if spec.ChecksumsURL == "" {
		rememberGitHubTool(spec, tool)
	}
	return tool, nil
}

func githubAssetSHA256(digest string) string {
	const prefix = "sha256:"
	if !strings.HasPrefix(strings.ToLower(digest), prefix) {
		return ""
	}
	h := strings.TrimSpace(digest[len(prefix):])
	if len(h) != 64 || !hex64.MatchString(h) {
		return ""
	}
	return strings.ToLower(h)
}

func fetchRelease(ctx context.Context, repo, version string) (*ghRelease, error) {
	var path string
	if version == "" || version == "latest" {
		path = fmt.Sprintf("%s/repos/%s/releases/latest", githubAPI, repo)
	} else {
		path = fmt.Sprintf("%s/repos/%s/releases/tags/%s", githubAPI, repo, version)
	}
	body, err := httpGetBody(ctx, path, "application/vnd.github+json")
	if err != nil {
		return nil, fmt.Errorf("binmgr: fetch release %s@%s: %w", repo, version, err)
	}
	var rel ghRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("binmgr: decode release %s: %w", repo, err)
	}
	return &rel, nil
}

func splitPlatform(p string) (goos, goarch string) {
	goos, goarch, _ = strings.Cut(p, "/")
	return goos, goarch
}

func archAliases(goarch string) []string {
	switch goarch {
	case "amd64":
		return []string{"amd64", "x86_64", "x64"}
	case "arm64":
		return []string{"arm64", "aarch64"}
	case "386":
		return []string{"386", "i386", "x86"}
	default:
		return []string{goarch}
	}
}

// DefaultAssetMatch is the matcher a GitHubSpec without AssetMatch uses:
// the asset name contains both goos and goarch. Exported so a test can ask
// what a spec would pick on another platform without resolving anything.
func DefaultAssetMatch(name, goos, goarch string) bool { return defaultAssetMatch(name, goos, goarch) }

func defaultAssetMatch(name, goos, goarch string) bool {
	n := strings.ToLower(name)
	if !strings.Contains(n, goos) {
		return false
	}
	for _, a := range archAliases(goarch) {
		if strings.Contains(n, a) {
			return true
		}
	}
	return false
}

// assetUsable filters out sidecars/signatures and, for a raw-binary tool (no
// Member, no Tree), compressed/archived assets; for an archive tool (a Member or
// a Tree request) it requires an extractable archive.
func assetUsable(name, member string, tree bool) bool {
	n := strings.ToLower(name)
	if isSidecar(n) {
		return false
	}
	archive := strings.HasSuffix(n, ".tar.gz") || strings.HasSuffix(n, ".tgz") || strings.HasSuffix(n, ".tar.zst") || strings.HasSuffix(n, ".zip")
	compressed := strings.HasSuffix(n, ".xz") || strings.HasSuffix(n, ".gz") || strings.HasSuffix(n, ".bz2") || strings.HasSuffix(n, ".zst")
	if member == "" && !tree {
		return !archive && !compressed
	}
	return archive
}

func isSidecar(n string) bool {
	for _, s := range []string{".sha256", ".sha512", ".md5", ".asc", ".sig", ".pem", ".cert", ".sbom", ".json", ".txt"} {
		if strings.HasSuffix(n, s) {
			return true
		}
	}
	return false
}

var (
	hex64 = regexp.MustCompile(`[a-fA-F0-9]{64}`)
	hex32 = regexp.MustCompile(`[a-fA-F0-9]{32}`)
)

// resolveChecksum finds the asset's checksum, preferring sha256 (a per-asset
// .sha256 sidecar, then a checksums file). A .md5 sidecar is consulted ONLY as a
// last resort and ONLY under the explicit BASHY_ALLOW_WEAK_CHECKSUM opt-in —
// md5 is collision-broken, so by default a tool that ships only md5 fails to
// resolve here and must be pinned (pins.go). Returns (sha256, md5) — at most one
// is non-empty.
//
// Detached signatures (.asc/.sig/.minisig) are intentionally NOT selected as the
// checksum source: a signature is only a trust anchor once verified against a
// PINNED public key / keyless identity, which needs a committed trust-root
// registry (a signature that travels with the release it signs is itself TOFU).
// That verification layer is tracked as a follow-up; see pins.go for the pinned
// trust root that closes the same hole for digests today.
func resolveChecksum(ctx context.Context, rel *ghRelease, asset ghAsset) (sha, md5sum string, err error) {
	if body, e := httpGetBody(ctx, asset.URL+".sha256", ""); e == nil {
		if h := hex64.FindString(string(body)); h != "" {
			return strings.ToLower(h), "", nil
		}
	}
	for _, a := range rel.Assets {
		ln := strings.ToLower(a.Name)
		// Recognize a checksums-list asset by common naming (checksums.txt,
		// sha256sums, SHASUMS256.txt, …) but never a signature/detached-sig file
		// (SHASUMS256.asc / .minisig / .sig) — those aren't digest lists.
		isChecksumList := strings.Contains(ln, "checksum") ||
			strings.Contains(ln, "sha256sum") ||
			strings.Contains(ln, "shasums") ||
			strings.HasSuffix(ln, ".sha256sum")
		isSig := strings.HasSuffix(ln, ".asc") || strings.HasSuffix(ln, ".sig") ||
			strings.HasSuffix(ln, ".minisig") || strings.HasSuffix(ln, ".pem") ||
			strings.HasSuffix(ln, ".gpg")
		if !isChecksumList || isSig {
			continue
		}
		body, e := httpGetBody(ctx, a.URL, "")
		if e != nil {
			continue
		}
		if h := digestForFile(string(body), asset.Name, hex64); h != "" {
			return h, "", nil
		}
	}
	// Last resort: a per-asset .md5 sidecar. MD5 is collision-broken, so a
	// release-supplied md5 is close to no integrity check at all (an attacker who
	// can rewrite the artifact can craft a colliding md5) — we do NOT resolve it by
	// default. It is fetched only when the operator has explicitly accepted a weak
	// check (BASHY_ALLOW_WEAK_CHECKSUM), matching the fail-closed gate in Ensure, so
	// a legitimately md5-only upstream is still reachable but never silently trusted.
	// The durable fix for such a tool is a committed sha256 pin (pins.go).
	if weakChecksumAllowed() {
		if body, e := httpGetBody(ctx, asset.URL+".md5", ""); e == nil {
			if h := hex32.FindString(string(body)); h != "" {
				return "", strings.ToLower(h), nil
			}
		}
	}
	return "", "", fmt.Errorf("binmgr: no trustworthy checksum (sha256) found for %s — commit a sha256 pin in pkg/binmgr/pins.go, or set BASHY_ALLOW_WEAK_CHECKSUM=1 to permit an md5-only upstream", asset.Name)
}

// digestForFile finds the checksum line naming filename in a `<digest>  filename`
// list and extracts the digest matching re.
func digestForFile(checksums, filename string, re *regexp.Regexp) string {
	for line := range strings.SplitSeq(checksums, "\n") {
		if strings.Contains(line, filename) {
			if h := re.FindString(line); h != "" {
				return strings.ToLower(h)
			}
		}
	}
	return ""
}

func httpGetBody(ctx context.Context, url, accept string) ([]byte, error) {
	if Offline() {
		return nil, fmt.Errorf("binmgr: BASHY_OFFLINE=1 refuses network lookup %s", url)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if tok := githubToken(); tok != "" && strings.HasPrefix(url, githubAPI) {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}

// githubToken finds a token to authenticate GitHub API calls (release lookup +
// asset download), so binmgr isn't limited to the 60/hr unauthenticated rate —
// which returns HTTP 403 in CI and breaks tool resolution (e.g. installing gh
// itself from cli/cli). GH_TOKEN comes FIRST to match gh's own precedence
// (GH_TOKEN > GITHUB_TOKEN): callers that set the gh-convention var — like the
// ci-failure workflow, which exports GH_TOKEN but not GITHUB_TOKEN — were
// otherwise seen as tokenless here and rate-limited.
func githubToken() string {
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "GIT_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}
