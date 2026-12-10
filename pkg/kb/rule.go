package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

// FindRule looks for an accepted ask-route rule in the requester's repo and
// host rings, in KB read order. Legacy pages can be cited by slug.
func FindRule(cwd string, keys ...string) (*Page, error) {
	p, _, err := findRule(cwd, false, keys...)
	return p, err
}

// UpdateRule serializes approval writeback and updates an existing visible rule
// in its ring. New decisions are drafted in the private host ring.
func UpdateRule(cwd, key string, update func(page *Page, draft bool) (write bool, err error)) error {
	if len(key) != 64 || strings.Trim(key, "0123456789abcdef") != "" {
		return fmt.Errorf("kb: invalid approval rule key %q — inspect the recorded question with bashy approve list", key)
	}
	host := DefaultDir()
	if err := os.MkdirAll(host, 0700); err != nil {
		return fmt.Errorf("kb: create rule ring: %w — create it with mkdir -p %q", err, host)
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(host, ".approval-rules.lock"), 5*time.Second, lockfile.Holder{Intent: "record approval rule"})
	if err != nil {
		return fmt.Errorf("kb: lock rule ring: %w — inspect it with bashy kb --dir %q doctor", err, host)
	}
	defer lock.Release()
	p, store, err := findRule(cwd, true, key)
	if err != nil {
		return err
	}
	draft := p == nil
	if draft {
		store = Open(host)
		p = &Page{Slug: "approval-rule-" + key, Type: "rule", RuleKey: key, Status: StatusCandidate}
		// A hidden page with the same slug must keep its lifecycle intact.
		existing, err := store.Load(p.Slug)
		if err == nil && existing != nil {
			return nil
		}
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("kb: load rule draft: %w — inspect it with bashy kb --dir %q doctor", err, host)
		}
	}
	write, err := update(p, draft)
	if err != nil || !write {
		return err
	}
	if err := store.Write(p, "approval-rule"); err != nil {
		return fmt.Errorf("kb: write approval rule: %w — inspect it with bashy kb --dir %q doctor", err, store.Dir())
	}
	return nil
}

// findRule shares ring order, scope and lifecycle checks for reading and updating rules.
func findRule(cwd string, candidates bool, keys ...string) (*Page, *Store, error) {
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
			return nil, nil, fmt.Errorf("kb: read %s rule pages: %w — inspect the ring with bashy kb --dir %q list", ring.name, err, ring.store.Dir())
		}
		if len(pages) == 0 {
			continue
		}
		tombs, err := ring.store.Tombstones()
		if err != nil {
			return nil, nil, fmt.Errorf("kb: read %s rule lifecycle: %w — inspect the ring with bashy kb --dir %q doctor", ring.name, err, ring.store.Dir())
		}
		pages = VisibleAt(pages, tombs, now)
		for _, key := range keys {
			for _, p := range pages {
				if p.Type == "rule" && p.EffForm() == FormPage && (p.Status == StatusValidated || candidates && p.Status == StatusCandidate) &&
					p.RuleKey == key && ScopeMatches(p, repo, runtime.GOOS) {
					return p, ring.store, nil
				}
			}
		}
	}
	return nil, nil, nil
}
