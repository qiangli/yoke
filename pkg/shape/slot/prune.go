package slot

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Prune removes retired checkpoint builds. A digest can be shared by multiple
// revisions. Retain every image still referenced by a live or recovery slot.
func (s Store) Prune(retired map[string]bool) error {
	root, err := s.Dir()
	if err != nil {
		return err
	}
	if _, err = os.Stat(filepath.Join(root, "versions")); os.IsNotExist(err) {
		return nil
	}
	l, err := s.lock()
	if err != nil {
		return err
	}
	defer l.Release()
	st, err := s.read()
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	protected := map[string]bool{}
	for _, v := range []*Version{st.Active, st.Previous, st.Release} {
		if v != nil {
			keep[v.Digest] = true
			protected[v.Revision] = true
		}
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := os.ReadDir(filepath.Join(root, "versions"))
	if err != nil {
		return err
	}
	var remove []Version
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		b, err := dir.ReadFile(filepath.Join("versions", entry.Name()))
		if err != nil {
			return err
		}
		var v Version
		if err = json.Unmarshal(b, &v); err != nil {
			return err
		}
		if err = s.validateVersion(v, false); err != nil {
			return err
		}
		if entry.Name() != versionKey(v)+".json" {
			return fmt.Errorf("shape slot: inconsistent build record %s", entry.Name())
		}
		if !retired[v.Revision] || protected[v.Revision] {
			keep[v.Digest] = true
			continue
		}
		remove = append(remove, v)
	}
	for _, v := range remove {
		if !keep[v.Digest] {
			if err = dir.Remove(filepath.Join("artifacts", v.Digest, s.binaryName())); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if err = dir.Remove(filepath.Join("versions", versionKey(v)+".json")); err != nil {
			return err
		}
	}
	return nil
}
