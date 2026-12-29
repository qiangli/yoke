package git

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-billy/v5/osfs"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	raw "github.com/go-git/go-git/v5/plumbing/format/config"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// go-git rejects negative fetch lines while opening a repository. Only
// removal interprets these itself. Keep the original options for matching,
// and decode the remaining settings normally for extension and hook checks.
func decodeRemovalConfig(data []byte) (*config.Config, error) {
	cfg, err := config.ReadConfig(bytes.NewReader(data))
	if !errors.Is(err, config.ErrRefSpecMalformedSeparator) {
		return cfg, err
	}
	positive, _, err := filterConfigSection(data, "", "", func(section, sub, key, value string) bool {
		return section == "remote" && key == "fetch" && strings.HasPrefix(value, "^")
	})
	if err != nil {
		return nil, err
	}
	cfg, err = config.ReadConfig(bytes.NewReader(positive))
	if err != nil {
		return nil, err
	}
	cfg.Raw = raw.New()
	if err := raw.NewDecoder(bytes.NewReader(data)).Decode(cfg.Raw); err != nil {
		return nil, err
	}
	return cfg, nil
}

func readRemovalConfig(path string) (*config.Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return removalConfig(data)
}

func removalConfig(data []byte) (*config.Config, error) {
	cfg, err := decodeRemovalConfig(data)
	if err != nil {
		return nil, err
	}
	if cfg.Raw.HasSection("include") || cfg.Raw.HasSection("includeIf") || cfg.Raw.Section("extensions").HasOption("worktreeconfig") {
		return nil, ErrUnsupported
	}
	return cfg, nil
}

func openRemoval(dir string) (*gogit.Repository, error) {
	path, err := localConfigPath(dir)
	if err != nil {
		return nil, err
	}
	st := filesystem.NewStorage(osfs.New(filepath.Dir(path)), cache.NewObjectLRUDefault())
	st.ReadExpandedConfig = func() (*config.Config, error) { return readRemovalConfig(path) }
	return gogit.Open(st, nil)
}

type removalScope struct {
	reverse, excluded []config.RefSpec
}

// A negative refspec matches the source recovered from a destination.
// An exclusion wins even when multiple mappings share the destination.
func (s removalScope) covers(name plumbing.ReferenceName) bool {
	covered := false
	for _, back := range s.reverse {
		if back.Match(name) {
			if config.MatchAny(s.excluded, back.Dst(name)) {
				return false
			}
			covered = true
		}
	}
	return covered
}

// Stage branch and remote settings together. Until every ref is gone the
// original config stays in place, so an interrupted removal can be retried.
func removeRemote(repo *gogit.Repository, dir, name string) (bool, error) {
	path, err := localConfigPath(dir)
	if err != nil {
		return false, err
	}
	prefix := "refs/remotes/" + name + "/"
	var scope removalScope
	found := false
	pending, err := prepareConfig(path, func(data []byte) ([]byte, error) {
		cfg, err := removalConfig(data)
		if err != nil {
			return nil, err
		}
		if cfg.Remotes[name] == nil {
			return data, nil
		}
		// Only delete an exclusive tracking namespace.
		if !validWritableRef(plumbing.ReferenceName(prefix + "HEAD")) {
			return nil, ErrUnsupported
		}
		for other := range cfg.Remotes {
			for _, value := range cfg.Raw.Section("remote").Subsection(other).OptionAll("fetch") {
				if pattern, negative := strings.CutPrefix(value, "^"); negative {
					if !strings.HasPrefix(pattern, "refs/") || strings.Count(pattern, "*") > 1 || plumbing.ReferenceName(strings.ReplaceAll(pattern, "*", "x")).Validate() != nil {
						return nil, ErrUnsupported
					}
					if other == name {
						scope.excluded = append(scope.excluded, config.RefSpec(pattern+":"+pattern))
					}
					continue
				}
				spec := config.RefSpec(strings.TrimPrefix(value, "+"))
				_, dst, _ := strings.Cut(string(spec), ":")
				if other == name {
					if spec.Validate() != nil || spec.IsDelete() || !strings.HasPrefix(dst, prefix) {
						return nil, ErrUnsupported
					}
					scope.reverse = append(scope.reverse, spec.Reverse())
				} else if stem, _, glob := strings.Cut(dst, "*"); strings.HasPrefix(stem, prefix) || glob && strings.HasPrefix(prefix, stem) {
					return nil, ErrUnsupported
				}
			}
		}
		data, found, err = filterConfigSection(data, "remote", name, func(section, sub, key, value string) bool {
			switch section {
			case "remote":
				return sub == "" && key == "pushdefault" && value == name
			case "branch":
				switch key {
				case "remote", "merge":
					// Git selects the upstream by the last remote, then
					// unsets each key only if it has a single value.
					return cfg.Branches[sub] != nil && cfg.Branches[sub].Remote == name &&
						len(rawLookupAll(cfg, "branch", sub, key)) == 1
				case "pushremote":
					return value == name
				}
			}
			return false
		})
		return data, err
	})
	if err != nil {
		return false, err
	}
	defer pending.drop()
	if !found {
		return false, nil
	}
	iter, err := repo.References()
	if err != nil {
		return false, err
	}
	var refs []*plumbing.Reference
	var head *plumbing.Reference
	if err := iter.ForEach(func(ref *plumbing.Reference) error {
		if !scope.covers(ref.Name()) {
			return nil
		}
		if ref.Name().String() == prefix+"HEAD" {
			head = ref
		} else if strings.HasPrefix(ref.Name().String(), prefix) {
			refs = append(refs, ref)
		}
		return nil
	}); err != nil {
		return false, err
	}
	if head != nil {
		refs = append([]*plumbing.Reference{head}, refs...)
	}
	for _, ref := range refs {
		if err := deleteTrackingRef(repo, filepath.Dir(path), ref); err != nil {
			return false, err
		}
	}
	return true, pending.commit()
}

// Delete the ref itself (never follow a symref), including any packed copy.
func deleteTrackingRef(repo *gogit.Repository, base string, ref *plumbing.Reference) error {
	name := ref.Name()
	if !validWritableRef(name) || (!name.IsRemote() && !name.IsTag()) || symlinkedParent(base, name.String()) != "" || symlinkedParent(base, "logs/"+name.String()) != "" {
		return ErrUnsupported
	}
	path := filepath.Join(base, name.String())
	log := filepath.Join(base, "logs", name.String())
	for _, p := range []string{path, log} {
		if info, err := os.Lstat(p); err == nil {
			if !info.Mode().IsRegular() {
				return ErrUnsupported
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0777); err != nil {
		return err
	}
	lock, release, err := filesystem.CreateOwnedFile(path+".lock", 0666)
	if err != nil {
		return err
	}
	defer release()
	defer lock.Close()
	current, err := repo.Reference(name, false)
	if err != nil {
		return err
	}
	if current.Strings() != ref.Strings() {
		return fmt.Errorf("reference %s changed while locking", name)
	}
	if err := repo.Storer.RemoveReference(name); err != nil {
		return err
	}
	if err := os.Remove(log); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
