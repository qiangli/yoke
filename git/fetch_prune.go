package git

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
)

func fetchPruneEnabled(ctx context.Context, opts FetchOptions, named bool) (bool, error) {
	if opts.Prune != nil {
		return *opts.Prune, nil
	}
	keys := []string{"fetch.prune"}
	if named {
		keys = append([]string{"remote." + opts.Remote + ".prune"}, keys...)
	}
	for _, key := range keys {
		value, ok, err := ConfigGetWithContext(ctx, opts.RepoPath, key)
		if err != nil {
			return false, err
		}
		if !ok {
			continue
		}
		value = strings.ToLower(value)
		if enabledStatusBool(value) {
			return true, nil
		}
		if disabledStatusBool(value) || value == "" {
			return false, nil
		}
		return false, fmt.Errorf("invalid boolean for %s", key)
	}
	return false, nil
}

// Snapshot candidates before transfer. Reverse each destination mapping
// independently: a single advertised source keeps a shared destination alive.
func planPrune(r *gogit.Repository, dir string, specs []config.RefSpec, adv []*plumbing.Reference) (func() error, error) {
	sources := make(map[plumbing.ReferenceName]bool, len(adv))
	for _, ref := range adv {
		sources[ref.Name()] = true
	}
	var reverse []config.RefSpec
	for _, spec := range specs {
		if spec.Validate() != nil || spec.IsDelete() {
			return nil, ErrUnsupported
		}
		if !strings.HasPrefix(spec.Src(), "refs/") && spec.Src() != "HEAD" {
			return nil, ErrUnsupported
		}
		reverse = append(reverse, config.RefSpec(strings.TrimPrefix(string(spec), "+")).Reverse())
	}
	path, err := localConfigPath(dir)
	if err != nil {
		return nil, err
	}
	iter, err := r.References()
	if err != nil {
		return nil, err
	}
	var stale []*plumbing.Reference
	err = iter.ForEach(func(ref *plumbing.Reference) error {
		name := ref.Name()
		if ref.Type() != plumbing.HashReference || (!name.IsTag() && !name.IsRemote()) {
			return nil
		}
		if name.IsRemote() && strings.HasSuffix(name.String(), "/HEAD") {
			return nil
		}
		covered := false
		for _, back := range reverse {
			if back.Match(name) {
				if sources[back.Dst(name)] {
					return nil
				}
				covered = true
			}
		}
		if covered {
			stale = append(stale, ref)
		}
		return nil
	})
	if err != nil || len(stale) == 0 {
		return nil, err
	}
	return func() error {
		for _, ref := range stale {
			if err := deleteTrackingRef(r, filepath.Dir(path), ref); err != nil {
				return err
			}
		}
		return nil
	}, nil
}
