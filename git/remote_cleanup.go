package git

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// Stage branch and remote settings together. Until every ref is gone the
// original config stays in place, so an interrupted removal can be retried.
func removeRemote(repo *gogit.Repository, dir, name string) (bool, error) {
	path, err := localConfigPath(dir)
	if err != nil {
		return false, err
	}
	prefix := "refs/remotes/" + name + "/"
	found := false
	pending, err := prepareConfig(path, func(data []byte) ([]byte, error) {
		cfg, err := config.ReadConfig(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		if cfg.Raw.HasSection("include") || cfg.Raw.HasSection("includeIf") || cfg.Raw.Section("extensions").HasOption("worktreeconfig") {
			return nil, ErrUnsupported
		}
		remote := cfg.Remotes[name]
		if remote == nil {
			return data, nil
		}
		// Only delete an exclusive tracking namespace.
		if !validWritableRef(plumbing.ReferenceName(prefix + "HEAD")) {
			return nil, ErrUnsupported
		}
		for other, r := range cfg.Remotes {
			for _, spec := range r.Fetch {
				_, dst, _ := strings.Cut(string(spec), ":")
				if other == name {
					if !strings.HasPrefix(dst, prefix) {
						return nil, ErrUnsupported
					}
				} else if stem, _, glob := strings.Cut(dst, "*"); strings.HasPrefix(stem, prefix) || glob && strings.HasPrefix(prefix, stem) {
					return nil, ErrUnsupported
				}
			}
		}
		data, found, err = filterConfigSection(data, "remote", name, func(section, sub, key string) bool {
			switch section {
			case "remote":
				return sub == "" && key == "pushdefault" && cfg.Raw.Section("remote").Option(key) == name
			case "branch":
				switch key {
				case "remote", "merge":
					return cfg.Branches[sub] != nil && cfg.Branches[sub].Remote == name
				case "pushremote":
					return cfg.Raw.Section("branch").Subsection(sub).Option(key) == name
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
