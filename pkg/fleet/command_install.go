package fleet

import (
	"context"
	"fmt"

	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/binmgr"
)

// Ensure provisions a download record's binary for this platform, cache
// first (no network on a hit), and returns its path. The record's digest for
// this platform is the trust root: absent → refused before any fetch; present
// → the fetched bytes are verified against it by binmgr.Ensure.
func EnsureCommand(ctx context.Context, c Command) (string, error) {
	if c.Mode() != atlas.RegisteredDownload {
		return "", fmt.Errorf("fleet: command %q is not a download record", c.Name)
	}
	if p := binmgr.CachedBinary(c.Name); p != "" {
		return p, nil
	}
	plat := binmgr.Platform()
	digest, ok := c.Download.SHA256[plat]
	if !ok {
		return "", fmt.Errorf("fleet: command %q: no sha256 for %s in the record; refusing to download unverified bytes", c.Name, plat)
	}
	var tool binmgr.Tool
	var err error
	if c.Download.GitHub != "" {
		tool, err = binmgr.ResolveGitHub(ctx, binmgr.GitHubSpec{
			Name: c.Name, Repo: c.Download.GitHub, Version: c.Download.Version, Member: c.Download.Member,
		})
		if err != nil {
			return "", err
		}
		// The record's digest overrides whatever the release advertised: the
		// reviewed YAML is the trust root, exactly as pins.go is for the
		// compiled-in externals.
		a := tool.Assets[plat]
		a.SHA256, a.SHA512, a.MD5 = digest, "", ""
		tool.Assets[plat] = a
	} else {
		tool = binmgr.ResolveURLPinned(binmgr.URLSpec{
			Name: c.Name, Version: c.Download.Version, URLTemplate: c.Download.URL, Member: c.Download.Member,
		}, digest)
	}
	return binmgr.Ensure(ctx, tool)
}
