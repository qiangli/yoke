package team

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

// RemoveScopedRoles removes every custom role whose scope is exactly scope
// (for example "sprint:791" or "task:<todo id>") and re-parents surviving
// children to the nearest surviving ancestor, as `team rm` does. Host roles
// and roles in other scopes are left untouched. It returns the removed
// labels, sorted. A missing store is a no-op.
func RemoveScopedRoles(scope string) ([]string, error) {
	scope = normalizeLabel(scope)
	if !validScope(scope) || scope == "host" {
		return nil, refuse("bashy team show", "invalid reclaim scope %q (expected sprint:N or task:ID)", scope)
	}
	path, err := storePath()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	lock, err := lockfile.Acquire(path+".lock", lockfile.Holder{Intent: "reclaim scoped team roles"})
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	r, err := load(path)
	if err != nil {
		return nil, err
	}
	var removed []string
	for label, entry := range r.Roles {
		if entry.Scope == scope {
			removed = append(removed, label)
		}
	}
	if len(removed) == 0 {
		return nil, nil
	}
	slices.Sort(removed)
	gone := make(map[string]bool, len(removed))
	parentOf := make(map[string]string, len(r.Roles))
	for label, entry := range r.Roles {
		parentOf[label] = entry.ReportsTo
	}
	for _, label := range removed {
		delete(r.Roles, label)
		gone[label] = true
	}
	// Re-parent survivors whose parent was removed to the nearest
	// surviving ancestor (skipping any chain of removed roles).
	for label, entry := range r.Roles {
		parent := entry.ReportsTo
		seen := map[string]bool{}
		for gone[parent] && !seen[parent] {
			seen[parent] = true
			parent = parentOf[parent]
		}
		if gone[parent] {
			return nil, fmt.Errorf("team: cannot re-parent %q: removed ancestor chain does not reach a surviving role", label)
		}
		if parent != entry.ReportsTo {
			entry.ReportsTo = parent
			r.Roles[label] = entry
		}
	}
	if err := save(path, r); err != nil {
		return nil, err
	}
	return removed, nil
}
