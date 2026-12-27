package git

import (
	"context"
	"errors"
	"fmt"
	"os"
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
		case "-q", "--quiet":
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
	if repo, err := openRepo(dir); err == nil {
		if wt, err := repo.Worktree(); err == nil {
			dir = wt.Filesystem.Root()
		}
		if r, err := repo.Remote(raw); err == nil && len(r.Config().URLs) != 0 {
			raw = r.Config().URLs[0]
		}
	}
	ep, err := transport.NewEndpoint(raw)
	if err != nil {
		return nil, ErrUnsupported
	}
	opts := &gogit.ListOptions{PeelingOption: gogit.AppendPeeled}
	switch ep.Protocol {
	case "https":
		// Ask for native credentials only when anonymous access is denied.
	case "ssh":
		if os.Getenv("GIT_SSH_COMMAND") != "" || os.Getenv("GIT_SSH") != "" {
			return nil, ErrUnsupported
		}
	case "file":
		if ep.Host != "" {
			return nil, ErrUnsupported
		}
		if strings.HasPrefix(raw, "file://") && !filepath.IsAbs(ep.Path) {
			return nil, ErrUnsupported
		}
		if !strings.HasPrefix(raw, "file://") && !filepath.IsAbs(raw) {
			ep.Path, err = filepath.Abs(filepath.Join(dir, raw))
			if err != nil {
				return nil, err
			}
		}
		if strings.HasPrefix(ep.Path, "/") && filepath.VolumeName(ep.Path[1:]) != "" {
			ep.Path = ep.Path[1:]
		}
		raw = ep.Path
		opts.PeelingOption = gogit.IgnorePeeled
	default:
		return nil, ErrUnsupported
	}
	patterns := positional[1:]
	for _, pattern := range patterns {
		if strings.Contains(pattern, "[[:") {
			return nil, ErrUnsupported
		}
	}

	remote := gogit.NewRemote(memory.NewStorage(), &config.RemoteConfig{URLs: []string{raw}})
	refs, err := remote.ListContext(ctx, opts)
	if auth := challengeAuth(err, opts.Auth, dir, raw); auth != nil {
		opts.Auth = auth
		refs, err = remote.ListContext(ctx, opts)
	}
	if err != nil && !errors.Is(err, transport.ErrEmptyRemoteRepository) {
		return nil, ErrUnsupported
	}

	// The file transport's go-git server does not advertise peeled tags.
	var repo *gogit.Repository
	for _, ref := range refs {
		if ep.Protocol != "file" || !ref.Name().IsTag() {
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

// Git matches the pattern at the start of the ref or after any slash.
func matchesRemoteRef(name string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	for {
		for _, pattern := range patterns {
			if wildmatchFlat(pattern, name) {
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
