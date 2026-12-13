package src

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/transport"
	ygit "github.com/qiangli/yoke/git"
	srchome "github.com/qiangli/yoke/pkg/src/home"
)

func validCheckoutPart(part string) bool {
	return part != "" && !strings.HasPrefix(part, ".") &&
		!strings.HasSuffix(part, ".") && !strings.ContainsAny(part, "/\\:<>|\"?* \t\r\n\x00") &&
		filepath.IsLocal(part)
}

func validCheckoutPath(repo string) bool {
	parts := strings.Split(repo, "/")
	switch len(parts) {
	case 1, 3:
	case 2:
		if parts[0] != "local" {
			return false
		}
	default:
		return false
	}
	for _, part := range parts {
		if !validCheckoutPart(part) {
			return false
		}
	}
	return len(parts) != 3 || parts[0] != "local"
}

// remoteCheckoutPath uses Git's URL and SSH parsing. Local transport paths
// name a seed on this host and have no host/owner identity.
func remoteCheckoutPath(remote string) string {
	endpoint, err := transport.NewEndpoint(remote)
	if err != nil || endpoint.Protocol == "file" || endpoint.Host == "" {
		return ""
	}
	name := strings.ToLower(endpoint.Host) + "/" +
		strings.TrimSuffix(strings.Trim(endpoint.Path, "/"), ".git")
	if strings.Count(name, "/") == 2 && validCheckoutPath(name) {
		return name
	}
	return ""
}

func checkoutPath(name, remote string) string {
	if module := remoteCheckoutPath(remote); module != "" {
		return module
	}
	return "local/" + name
}

func checkoutRemote(dir string) (string, error) {
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return "", err
	}
	cfg, err := r.Config()
	if err != nil {
		return "", err
	}
	remoteNames := []string{upstreamRemote, "origin"}
	if head, err := r.Head(); err == nil && head.Name().IsBranch() {
		if branch := cfg.Branches[head.Name().Short()]; branch != nil {
			remoteNames = append([]string{branch.Remote}, remoteNames...)
		}
	}
	if len(cfg.Remotes) == 1 {
		for name := range cfg.Remotes {
			remoteNames = append(remoteNames, name)
		}
	}
	for _, name := range remoteNames {
		if remote := cfg.Remotes[name]; remote != nil && len(remote.URLs) > 0 {
			return remote.URLs[0], nil
		}
	}
	return "", nil
}

// checkoutExists checks only real checkout directories. A linked worktree
// or symlink cannot be relocated by renaming a self-contained checkout.
func checkoutExists(dir string) (bool, error) {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) || err == nil && !info.IsDir() {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	info, err = os.Lstat(filepath.Join(dir, ".git"))
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil && info.IsDir(), err
}

var errCheckoutMissing = errors.New("checkout is not fetched")
var renameCheckout = os.Rename
var plainCheckoutArg = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)

// ResolveCheckout returns the installed checkout and migrates a clean flat
// checkout on first use. If the checkout is in use, it stays at its old path
// and a notice goes to stderr. A dirty legacy checkout returns a move command.
func ResolveCheckout(home, repo string) (string, error) {
	dir, _, err := resolveCheckout(home, repo, true)
	return dir, err
}

// CheckoutDestination also returns a path for a checkout that has not been
// created yet. Existing checkouts follow the same migration as ResolveCheckout.
func CheckoutDestination(home, repo string) (string, error) {
	dir, err := ResolveCheckout(home, repo)
	if errors.Is(err, errCheckoutMissing) {
		return dir, nil
	}
	return dir, err
}

// RequireManagedCheckout verifies that source names the installed checkout.
// A source registered before a layout migration may still name the old path.
func RequireManagedCheckout(home, repo, source string) (string, error) {
	want, err := ResolveCheckout(home, repo)
	if err != nil {
		return "", err
	}
	got, err := filepath.Abs(source)
	if err != nil {
		return "", err
	}
	got = srchome.RelocatedCheckout(got)
	want, err = filepath.Abs(want)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(got); err == nil {
		got = resolved
	}
	if resolved, err := filepath.EvalSymlinks(want); err == nil {
		want = resolved
	}
	if got != want {
		return "", fmt.Errorf("shaped app %s source is %s, want the managed src checkout %s", repo, got, want)
	}
	return want, nil
}

// ResolveLegacySource migrates a configured source when it names an old
// managed checkout. Sources registered outside the managed layout are kept.
func ResolveLegacySource(home, repo, source string) (string, error) {
	if source != "" && validCheckoutPart(repo) {
		flat, err := filepath.Abs(filepath.Join(SrcDir(home), repo))
		if err != nil {
			return "", err
		}
		got, err := filepath.Abs(source)
		if err != nil {
			return "", err
		}
		if got == flat {
			return ResolveCheckout(home, repo)
		}
	}
	return source, nil
}

func repoDir(home, repo string) (string, error) {
	if !validCheckoutPart(repo) {
		return "", fmt.Errorf("src: invalid repo name %q", repo)
	}
	return ResolveCheckout(home, repo)
}

// resolveCheckout returns the proposed destination even when it is missing.
// alias identifies the installation record used for the resolved checkout.
func resolveCheckout(home, repo string, migrate bool) (string, string, error) {
	return resolveCheckoutWithNotices(home, repo, migrate, os.Stderr)
}

func resolveCheckoutWithNotices(home, repo string, migrate bool, notices io.Writer) (string, string, error) {
	if !validCheckoutPath(repo) {
		return "", "", fmt.Errorf("src: invalid repo name %q", repo)
	}
	root := SrcDir(home)
	alias := repo
	rel := repo
	explicit := strings.Contains(repo, "/")
	if !explicit {
		upstream, private, err := declaredRecord(home, repo)
		if err != nil {
			return "", "", err
		}
		if !private && allowedRepos[repo] != "" {
			if remoteCheckoutPath(upstream) == "" {
				upstream = allowedRepos[repo]
			}
		} else if !private {
			upstream = ""
		}
		rel = checkoutPath(repo, upstream)
	}
	if err := checkLayoutParents(root, rel); err != nil {
		return "", "", err
	}
	dest := filepath.Join(root, filepath.FromSlash(rel))
	exists, err := checkoutExists(dest)
	if err != nil {
		return "", "", err
	}
	legacyNames := []string{repo}
	if explicit {
		legacyNames = []string{filepath.Base(dest)}
		if canonical, ok := aliasForPath(rel); ok {
			alias = canonical
			if canonical != legacyNames[0] {
				legacyNames = append(legacyNames, canonical)
			}
		}
		// A declaration can use a different name than its remote.
		name, err := declaredAlias(home, rel)
		if err != nil {
			return "", "", err
		}
		if name != "" {
			alias = name
			legacyNames = []string{name}
		}
	}
	for _, name := range legacyNames {
		legacy := filepath.Join(root, name)
		present, err := checkoutExists(legacy)
		if err != nil {
			return "", "", err
		}
		if !present {
			continue
		}
		remote, err := checkoutRemote(legacy)
		if err != nil {
			// A concurrent resolver may already have installed it.
			if moved := srchome.RelocatedCheckout(legacy); moved != legacy && (!explicit || moved == dest) {
				return moved, alias, nil
			}
			return "", "", err
		}
		target := checkoutPath(name, remote)
		// A local clone of the installation seed has the identity of the
		// pinned repository. Independently initialized trees have none.
		if canonical := allowedRepos[name]; canonical != "" && filepath.Dir(remote) == SeedDir(home) &&
			(filepath.Base(remote) == name || filepath.Base(remote) == name+".git") {
			target = checkoutPath(name, canonical)
		}
		if explicit && target != rel {
			continue
		}
		if !migrate {
			return legacy, alias, nil
		}
		if err := checkLayoutParents(root, target); err != nil {
			return "", "", err
		}
		dest = filepath.Join(root, filepath.FromSlash(target))
		dir, err := relocateCheckout(root, name, legacy, dest)
		if err != nil {
			return "", "", err
		}
		if dir == legacy {
			arg := repo
			if !plainCheckoutArg.MatchString(arg) {
				arg = quoteStarterArg(arg)
			}
			fmt.Fprintf(notices, "src: keeping the checkout at %s because it is in use. Stop anything running from that path, then run bashy src fetch %s again before starting it back up. If the outpost service is using the checkout, run the command while the service is stopped during a restart.\n", legacy, arg)
		}
		return dir, alias, nil
	}
	if !explicit {
		old := filepath.Join(root, repo)
		if moved := srchome.RelocatedCheckout(old); moved != old {
			return moved, alias, nil
		}
	}
	if exists {
		return dest, alias, nil
	}
	if !explicit {
		local := filepath.Join(root, "local", repo)
		if present, err := checkoutExists(local); err != nil {
			return "", "", err
		} else if present {
			return local, alias, nil
		}
	}
	return dest, alias, fmt.Errorf("src: repo %q is not fetched (no checkout at %s): %w", repo, dest, errCheckoutMissing)
}

func relocateCheckout(root, name, old, dest string) (string, error) {
	if _, err := os.Lstat(dest); err == nil {
		if checkoutMoved(old, dest) {
			return dest, nil
		}
		return retireDuplicateCheckout(root, name, old, dest)
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := requireClean(old); err != nil {
		if checkoutMoved(old, dest) {
			return dest, nil
		}
		return "", fmt.Errorf("src: checkout stays at %s: %w; to move it after resolving the problem, run mkdir -p %s && mv %s %s",
			old, err, quoteStarterArg(filepath.Dir(dest)), quoteStarterArg(old), quoteStarterArg(dest))
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, dest)
	if err != nil {
		return "", err
	}
	// Write ahead so persisted paths survive the move even if the process
	// stops immediately after renaming. Readers follow the record only once
	// the old path is gone and a checkout exists at the recorded destination.
	record := srchome.RelocationRecord(old)
	if err := writeAtomic(record, []byte(filepath.ToSlash(rel)+"\n"), 0600); err != nil {
		return "", fmt.Errorf("src: record the checkout move for %s: %w", name, err)
	}
	if err := renameCheckout(old, dest); err != nil {
		if checkoutMoved(old, dest) {
			return dest, nil
		}
		if checkoutInUse(err, runtime.GOOS) {
			if present, _ := checkoutExists(old); present {
				return old, nil
			}
		}
		return "", fmt.Errorf("src: move %s to %s: %w", old, dest, err)
	}
	return dest, nil
}

func checkoutInUse(err error, goos string) bool {
	const (
		windowsAccessDenied     = syscall.Errno(5)
		windowsSharingViolation = syscall.Errno(32)
	)
	return errors.Is(err, syscall.EBUSY) || goos == "windows" &&
		(errors.Is(err, windowsAccessDenied) || errors.Is(err, windowsSharingViolation))
}

func checkoutMoved(old, dest string) bool {
	present, err := checkoutExists(old)
	if err != nil || present {
		return false
	}
	installed, err := checkoutExists(dest)
	return err == nil && installed
}

// installedPaths visits the layout directories and stops at checkout roots.
func installedPaths(root string) ([]string, error) {
	var paths []string
	err := filepath.WalkDir(root, func(dir string, entry fs.DirEntry, err error) error {
		if dir == root && os.IsNotExist(err) {
			return nil
		}
		if err != nil || dir == root || !entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		depth := strings.Count(rel, "/")
		if !validCheckoutPart(entry.Name()) || depth > 2 {
			return filepath.SkipDir
		}
		if validCheckoutPath(rel) {
			present, err := checkoutExists(dir)
			if err != nil {
				return err
			}
			if present {
				paths = append(paths, rel)
				return filepath.SkipDir
			}
		}
		if depth == 2 || depth == 1 && strings.HasPrefix(rel, "local/") {
			return filepath.SkipDir
		}
		return nil
	})
	return paths, err
}

func aliasForPath(rel string) (string, bool) {
	for _, name := range AllowedRepos() {
		if remoteCheckoutPath(allowedRepos[name]) == rel {
			return name, true
		}
	}
	if rel == dhntBashyCheckout {
		return "bashy", true
	}
	if name, ok := strings.CutPrefix(rel, "local/"); ok {
		return name, true
	}
	return rel, false
}

// requireVacant refuses a destination that git could otherwise reuse or replace.
func requireVacant(dest string) error {
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("src: checkout destination %s already exists", dest)
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

func declaredAlias(home, rel string) (string, error) {
	records, err := configuredUpstreams(home)
	if err != nil {
		return "", err
	}
	for name, raw := range records {
		tiers, err := tiersOf(raw)
		if err != nil {
			return "", err
		}
		if validCheckoutPart(name) && tiers[privateKey] == "true" && checkoutPath(name, tiers["upstream"]) == rel {
			return name, nil
		}
	}
	return "", nil
}

// checkLayoutParents allows the configured src root to live on a different
// volume but refuses redirects inside it before reading or moving a checkout.
func checkLayoutParents(root, rel string) error {
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		root = filepath.Join(root, part)
		info, err := os.Lstat(root)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("src: checkout parent %s is not a directory", root)
		}
	}
	return nil
}

// retireDuplicateCheckout settles a legacy flat checkout whose new-layout
// destination already exists (an older release fetched both). When both are
// clean at the same commit they are the same checkout: the legacy one is
// renamed aside and the relocation record points its persisted paths (for
// example registered commands) at the destination. Otherwise both are kept
// and the error names how to resolve it.
func retireDuplicateCheckout(root, name, old, dest string) (string, error) {
	oldHead, oldErr := ygit.ResolveCommit(old, "HEAD")
	destHead, destErr := ygit.ResolveCommit(dest, "HEAD")
	same := oldErr == nil && destErr == nil && oldHead == destHead &&
		requireClean(old) == nil && requireClean(dest) == nil
	if !same {
		return "", fmt.Errorf("src: cannot move %s to %s: destination already exists and differs (local changes or another commit); "+
			"inspect them with `bashy git -C %s status` and `bashy git -C %s log -1`, then set the one you do not use aside, "+
			"e.g. mv %s %s",
			old, dest, quoteStarterArg(old), quoteStarterArg(old),
			quoteStarterArg(old), quoteStarterArg(old+".legacy"))
	}
	rel, err := filepath.Rel(root, dest)
	if err != nil {
		return "", err
	}
	aside := old + ".legacy-" + shortSHA(oldHead)
	if err := os.Rename(old, aside); err != nil {
		return "", fmt.Errorf("src: set the duplicate checkout %s aside: %w; run mv %s %s",
			old, err, quoteStarterArg(old), quoteStarterArg(aside))
	}
	if err := writeAtomic(srchome.RelocationRecord(old), []byte(filepath.ToSlash(rel)+"\n"), 0600); err != nil {
		return "", fmt.Errorf("src: record the checkout move for %s: %w", name, err)
	}
	fmt.Fprintf(os.Stderr, "bashy: src: %s duplicated %s at the same commit; set it aside as %s\n", old, dest, aside)
	return dest, nil
}
