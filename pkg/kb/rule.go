package kb

import (
	"fmt"
	"path/filepath"
	"runtime"
	"time"
)

// FindRule looks for an accepted ask-route rule in the requester's repo and
// host rings, in KB read order. Legacy pages can be cited by slug.
func FindRule(cwd string, keys ...string) (*Page, error) {
	repo := ""
	if cwd != "" {
		if root := repoRootOf(cwd); root != "" {
			repo = filepath.Base(root)
		}
	}
	now := time.Now()
	for _, ring := range kbRingsAt(cwd) {
		pages, err := ring.store.List()
		if err != nil {
			return nil, fmt.Errorf("kb: read %s rule pages: %w — inspect the ring with bashy kb --dir %q list", ring.name, err, ring.store.Dir())
		}
		if len(pages) == 0 {
			continue
		}
		tombs, err := ring.store.Tombstones()
		if err != nil {
			return nil, fmt.Errorf("kb: read %s rule lifecycle: %w — inspect the ring with bashy kb --dir %q doctor", ring.name, err, ring.store.Dir())
		}
		pages = VisibleAt(pages, tombs, now)
		for _, key := range keys {
			for _, p := range pages {
				if p.Type == "rule" && p.EffForm() == FormPage && p.Status == StatusValidated &&
					p.RuleKey == key && ScopeMatches(p, repo, runtime.GOOS) {
					return p, nil
				}
			}
		}
	}
	return nil, nil
}
