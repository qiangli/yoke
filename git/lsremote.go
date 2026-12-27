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
	var heads, tags, exitCode, endOptions, symref, quiet bool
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
			quiet = true
		case "--symref":
			symref = true
		case "--exit-code":
			exitCode = true
		default:
			return nil, ErrUnsupported
		}
	}
	if len(ConfigOverridesFromContext(ctx)) != 0 {
		return nil, ErrUnsupported
	}
	implicit := len(positional) == 0
	if implicit {
		positional = []string{"origin"}
	}
	raw := positional[0]
	if repo, err := openRepo(dir); err == nil {
		if implicit {
			if remotes, e := repo.Remotes(); e == nil && len(remotes) == 1 {
				raw = remotes[0].Config().Name
			}
			if head, e := repo.Reference(plumbing.HEAD, false); e == nil && head.Target().IsBranch() {
				if b, e := repo.Branch(head.Target().Short()); e == nil && b.Remote != "" {
					raw = b.Remote
				}
			}

		}
		if r, e := repo.Remote(raw); e == nil && len(r.Config().URLs) > 0 {
			raw = r.Config().URLs[0]
			if wt, e := repo.Worktree(); e == nil {
				dir = wt.Filesystem.Root()
			}
		} else if implicit && raw != "." {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: No remote configured to list refs from.\n"}, nil
		}
	} else if implicit {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: No remote configured to list refs from.\n"}, nil
	}
	displayURL := raw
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

	var refs []*plumbing.Reference
	var repo *gogit.Repository
	localRepo := ep.Protocol == "file"
	if localRepo {
		if fi, e := os.Stat(ep.Path); e == nil && fi.Mode().IsRegular() {
			localRepo = false
		}
	}
	if localRepo {
		repo, err = openLinkedAt(ep.Path, false)
		if err != nil {
			return nil, fmt.Errorf("cannot list refs in %s: %w", ep.Path, err)
		}
		for _, key := range []string{"transfer.hideRefs", "uploadpack.hideRefs"} {
			if _, ok, e := ConfigGet(ep.Path, key); e != nil {
				return nil, e
			} else if ok {
				return nil, fmt.Errorf("native ls-remote cannot apply %s", key)
			}
		}
		iter, err := repo.References()
		if err != nil {
			return nil, err
		}
		err = iter.ForEach(func(r *plumbing.Reference) error {
			if r.Name() == plumbing.HEAD || strings.HasPrefix(r.Name().String(), "refs/") {
				refs = append(refs, r)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	} else {
		remote := gogit.NewRemote(memory.NewStorage(), &config.RemoteConfig{URLs: []string{raw}})
		refs, err = remote.ListContext(ctx, opts)
		if auth := challengeAuth(err, opts.Auth, dir, raw); auth != nil {
			opts.Auth = auth
			refs, err = remote.ListContext(ctx, opts)
		}
		if err != nil && !errors.Is(err, transport.ErrEmptyRemoteRepository) {
			return nil, ErrUnsupported
		}

	}
	for _, ref := range refs {
		if repo == nil || !ref.Name().IsTag() {
			continue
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
		if ref.Type() == plumbing.SymbolicReference {
			if repo != nil {
				if resolved, e := repo.Reference(ref.Name(), true); e == nil {
					hash = resolved.Hash()
				}
			} else {
				for _, target := range refs {
					if target.Name() == ref.Target() {
						hash = target.Hash()
						break
					}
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
	if implicit && !quiet {
		result.Stderr = "From " + displayURL + "\n"
	}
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
