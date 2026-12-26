// Package gh runs the GitHub CLI (cli/cli) as a managed external binary
// (pkg/binmgr): downloaded → sha256-verified → cached, never compiled in.
// `bashy gh …` is a transparent passthrough — it ensures the gh binary, then
// execs it with your args. Together with `bashy act` (run workflows locally),
// `bashy go` (build/test), and the built-in git, gh closes the CI/CD loop
// entirely inside bashy: clone → build/test → act (local) → gh (PRs, trigger +
// watch the real github runs, `gh api`) → push/merge. cli/cli is MIT.
//
// Part of the "every good Go tool becomes a bashy ext" direction — see
// dhnt/docs/external-binary-builtins.md + local-p2p-cicd.md.
package gh

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/external/notrack"
	"github.com/qiangli/yoke/pkg/binmgr"
)

// DefaultVersion is the reviewed cli/cli release; its per-platform archive
// digests are committed in pkg/binmgr/pins.go. $GH_VERSION selects another
// release only if it is pinned there too — "latest" is never resolved.
const DefaultVersion = "v2.102.0"

// Spec is the binmgr GitHub spec. cli/cli ships per-platform archives
// (gh_<ver>_linux_amd64.tar.gz, gh_<ver>_macOS_arm64.zip, gh_<ver>_windows_amd64.zip)
// with the binary nested at `gh_<ver>_<os>_<arch>/bin/gh` (matched by basename;
// the Windows `.exe` is handled by binmgr). The darwin→macOS token is mapped in
// AssetMatch.
func Spec(version string) binmgr.GitHubSpec {
	if version == "" {
		version = DefaultVersion
	}
	return binmgr.GitHubSpec{
		Name: "gh", Repo: "cli/cli", Version: version,
		Member: "gh", AssetMatch: assetMatch,
	}
}

// assetMatch maps Go's goos onto gh's release tokens (darwin→macos; arch tokens
// amd64/arm64 are Go-standard).
func assetMatch(name, goos, goarch string) bool {
	n := strings.ToLower(name)
	osTok := goos
	if goos == "darwin" {
		osTok = "macos"
	}
	suffix := "_" + osTok + "_" + goarch
	return strings.HasPrefix(n, "gh_") &&
		(strings.HasSuffix(n, suffix+".tar.gz") || strings.HasSuffix(n, suffix+".zip"))
}

// Ensure fetches (if needed) the gh binary and returns its cached path. It
// fails closed, before any network, when the version has no committed pin.
func Ensure(ctx context.Context, version string) (string, error) {
	spec := Spec(version)
	if _, ok := binmgr.PinnedSHA256(spec.Name, spec.Version, binmgr.Platform()); !ok {
		fix := "run 'bashy self update' to update bashy"
		if strings.TrimSpace(os.Getenv("GH_VERSION")) != "" {
			fix = "unset GH_VERSION to use the tested version"
		}
		return "", fmt.Errorf("gh: %s has no committed sha256 pin for %s — refusing unverified download (%s)", spec.Version, binmgr.Platform(), fix)
	}
	tool, err := binmgr.ResolveGitHub(ctx, spec)
	if err != nil {
		return "", fmt.Errorf("gh: resolve: %w", err)
	}
	tool.RequireCommittedSHA256 = true
	return binmgr.Ensure(ctx, tool)
}

// ChildEnv returns env with gh tracking disabled (GH_NO_UPDATE_NOTIFIER=1, etc).
func ChildEnv(env []string) []string { return notrack.Env(env) }

// Only these commands can persist a broken helper if the link is missing.
func writesGitHelper(args []string) bool {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if args[0] == "-R" || args[0] == "--repo" {
			if len(args) < 2 {
				return false
			}
			args = args[1:]
		}
		args = args[1:]
	}
	return len(args) >= 2 && args[0] == "auth" && (args[1] == "login" || args[1] == "setup-git")
}

// managedEnv lets gh write a version-independent executable into Git config.
// A hard link survives eviction of the old release. Refresh it on subsequent
// invocations, even if the first command after an upgrade isn't an auth command.
func managedEnv(bin string, args []string) ([]string, error) {
	env := ChildEnv(os.Environ())
	if os.Getenv("GH_PATH") != "" {
		return env, nil
	}
	root, err := binmgr.CacheDir()
	if err != nil {
		return nil, err
	}
	// gh quotes helper names containing spaces with single quotes. Keep the
	// entire path quoted in Git's shell snippet, including custom cache roots.
	dir, err := filepath.Abs(filepath.Join(root, "git helpers"))
	if err != nil {
		return nil, err
	}
	stable := filepath.Join(dir, binmgr.BinaryName("gh"))
	current, err := os.Lstat(stable)
	if os.IsNotExist(err) && !writesGitHelper(args) {
		return env, nil
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if strings.ContainsAny(stable, "'\r\n") {
		return nil, fmt.Errorf("gh: cache path cannot be quoted safely in a Git credential helper")
	}
	source, err := os.Stat(bin)
	if err != nil {
		return nil, err
	}
	if current == nil || !os.SameFile(current, source) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		tmp, err := os.MkdirTemp(dir, ".gh-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmp)
		link := filepath.Join(tmp, filepath.Base(stable))
		if err := os.Link(bin, link); err != nil {
			return nil, err
		}
		if err := os.Rename(link, stable); err != nil {
			return nil, err
		}
	}
	return append(env, "GH_PATH="+stable), nil
}

// NewGhCmd is the `bashy gh` front-door: a transparent passthrough to the managed
// GitHub CLI. $GH_VERSION selects a pinned release; all args pass through to gh.
func NewGhCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "gh",
		Short: "Run the GitHub CLI (cli/cli) as a managed external binary",
		Long: `gh runs the GitHub CLI — downloaded, sha256-verified, and cached by binmgr
(not compiled in). All args pass through to gh ($GH_VERSION selects a pinned release).
With bashy act + go + git it closes the CI/CD loop without any system tooling.`,
		DisableFlagParsing: true,
		SilenceUsage:       true,
		RunE: func(cmd *cobra.Command, args []string) error {
			bin, err := Ensure(cmd.Context(), os.Getenv("GH_VERSION"))
			if err != nil {
				return err
			}
			c := binmgr.Command(cmd.Context(), bin, args...)
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			c.Env, err = managedEnv(bin, args)
			if err != nil {
				if writesGitHelper(args) {
					return fmt.Errorf("gh: prepare Git credential helper: %w", err)
				}
				cmd.PrintErrf("gh: warning: Git credential helper refresh failed (%q). Free the cache and rerun bashy gh auth setup-git.\n", err)
				c.Env = ChildEnv(os.Environ())
			}
			return c.Run()
		},
	}
}
