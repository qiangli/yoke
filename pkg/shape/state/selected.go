package state

import (
	"os"
	"path/filepath"
)

// SelectedRevisions lists only the revision pointers protected from shared
// build eviction. No private data or principal names are returned.
func SelectedRevisions(home, app string) ([]string, error) {
	s, err := OpenAt(home, app, "host")
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(s.Dir())
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var revisions []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		st, err := (&Store{dir: filepath.Join(dir, entry.Name())}).Read()
		if err != nil {
			return nil, err
		}
		for _, rev := range []string{st.ActiveRevision, st.LastKnownGood} {
			if rev != "" {
				revisions = append(revisions, rev)
			}
		}
	}
	return revisions, nil
}
