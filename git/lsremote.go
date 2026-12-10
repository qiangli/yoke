package git

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/storage/memory"
)

func nativeLsRemote(ctx context.Context, _ string, args []string) (*ExecResult, error) {
	var heads, tags, exitCode, endOptions bool
	var positional []string
	for _, arg := range args {
		if endOptions || !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
			continue
		}
		switch arg {
		case "--":
			endOptions = true
		case "--heads", "--branches", "-h":
			heads = true
		case "--tags", "-t":
			tags = true
		case "--exit-code":
			exitCode = true
		default:
			return nil, ErrUnsupported
		}
	}
	if len(positional) == 0 || len(ConfigOverridesFromContext(ctx)) != 0 {
		return nil, ErrUnsupported
	}
	ep, err := transport.NewEndpoint(positional[0])
	// Hosts, credentials, SSH commands and named remotes use Git's
	// transport configuration. The in-process file transport needs none.
	if err != nil || ep.Protocol != "file" || ep.Host != "" || !strings.HasPrefix(positional[0], "file://") {
		return nil, ErrUnsupported
	}
	// file:///C:/... has a URL path with a leading slash before the drive.
	if strings.HasPrefix(ep.Path, "/") && filepath.VolumeName(ep.Path[1:]) != "" {
		ep.Path = ep.Path[1:]
	}
	if !filepath.IsAbs(ep.Path) {
		return nil, ErrUnsupported
	}
	patterns := positional[1:]
	for _, pattern := range patterns {
		if strings.ContainsAny(pattern, "[\\") {
			return nil, ErrUnsupported
		}
	}

	remote := gogit.NewRemote(memory.NewStorage(), &config.RemoteConfig{URLs: []string{ep.Path}})
	refs, err := remote.ListContext(ctx, &gogit.ListOptions{PeelingOption: gogit.IgnorePeeled})
	if err != nil && !errors.Is(err, transport.ErrEmptyRemoteRepository) {
		return nil, ErrUnsupported
	}

	// The file transport's go-git server does not advertise peeled tags.
	var repo *gogit.Repository
	for _, ref := range refs {
		if !ref.Name().IsTag() {
			continue
		}
		if repo == nil {
			repo, err = openRepo(ep.Path)
			if err != nil {
				return nil, ErrUnsupported
			}
		}
		hash := ref.Hash()
		for {
			tag, err := repo.TagObject(hash)
			if errors.Is(err, plumbing.ErrObjectNotFound) {
				break
			}
			if err != nil {
				return nil, ErrUnsupported
			}
			hash = tag.Target
			if tag.TargetType != plumbing.TagObject {
				break
			}
		}
		if hash != ref.Hash() {
			refs = append(refs, plumbing.NewHashReference(ref.Name()+"^{}", hash))
		}
	}

	sort.Slice(refs, func(i, j int) bool { return refs[i].Name() < refs[j].Name() })
	var out strings.Builder
	for _, ref := range refs {
		if (heads || tags) && !(heads && ref.Name().IsBranch()) && !(tags && ref.Name().IsTag()) {
			continue
		}
		hash := ref.Hash()
		if ref.Type() == plumbing.SymbolicReference && ref.Name() == plumbing.HEAD {
			for _, target := range refs {
				if target.Name() == ref.Target() {
					hash = target.Hash()
					break
				}
			}
		}
		if hash != plumbing.ZeroHash && matchesRemoteRef(ref.Name().String(), patterns) {
			fmt.Fprintf(&out, "%s\t%s\n", hash, ref.Name())
		}
	}
	result := &ExecResult{Stdout: out.String()}
	if exitCode && out.Len() == 0 {
		result.ExitCode = 2
	}
	return result, nil
}

// Git's glob matches at the start of a ref or after any slash. Wildcards
// may match slashes, so mask them before using path.Match.
func matchesRemoteRef(name string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	for {
		for _, pattern := range patterns {
			if match, _ := path.Match(strings.ReplaceAll(pattern, "/", "\x00"), strings.ReplaceAll(name, "/", "\x00")); match {
				return true
			}
		}
		_, tail, found := strings.Cut(name, "/")
		if !found {
			return false
		}
		name = tail
	}
}
