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

func nativeLsRemote(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	var heads, tags, exitCode, endOptions, symref bool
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
		case "--symref":
			symref = true
		case "--exit-code":
			exitCode = true
		default:
			return nil, ErrUnsupported
		}
	}
	if len(positional) == 0 || len(ConfigOverridesFromContext(ctx)) != 0 {
		return nil, ErrUnsupported
	}
	raw := positional[0]
	if symref && !strings.Contains(raw, ":") {
		repo, err := openRepo(dir)
		if err != nil {
			return nil, ErrUnsupported
		}
		r, err := repo.Remote(raw)
		if err != nil || len(r.Config().URLs) == 0 {
			return nil, ErrUnsupported
		}
		raw = r.Config().URLs[0]
	}
	ep, err := transport.NewEndpoint(raw)
	if err != nil {
		return nil, ErrUnsupported
	}
	// The default-branch query needs only the advertised HEAD and its
	// target. No tag peeling or host credential helper is needed on
	// a public HTTPS origin. Preserve fallback for other transports.
	headOnly := symref && len(positional) == 2 && positional[1] == "HEAD"
	switch {
	case ep.Protocol == "https" && headOnly && ep.User == "" && ep.Password == "":
	case ep.Protocol == "file" && ep.Host == "" && strings.HasPrefix(raw, "file://"):
		if strings.HasPrefix(ep.Path, "/") && filepath.VolumeName(ep.Path[1:]) != "" {
			ep.Path = ep.Path[1:]
		}
		if !filepath.IsAbs(ep.Path) {
			return nil, ErrUnsupported
		}
		raw = ep.Path
	default:
		return nil, ErrUnsupported
	}
	patterns := positional[1:]
	for _, pattern := range patterns {
		if strings.ContainsAny(pattern, "[\\") {
			return nil, ErrUnsupported
		}
	}

	remote := gogit.NewRemote(memory.NewStorage(), &config.RemoteConfig{URLs: []string{raw}})
	refs, err := remote.ListContext(ctx, &gogit.ListOptions{PeelingOption: gogit.IgnorePeeled})
	if err != nil && !errors.Is(err, transport.ErrEmptyRemoteRepository) {
		return nil, ErrUnsupported
	}

	// The file transport's go-git server does not advertise peeled tags.
	var repo *gogit.Repository
	for _, ref := range refs {
		if headOnly || !ref.Name().IsTag() {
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
			if symref && ref.Type() == plumbing.SymbolicReference {
				fmt.Fprintf(&out, "ref: %s\t%s\n", ref.Target(), ref.Name())
			}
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
