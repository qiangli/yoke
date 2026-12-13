package src

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	ygit "github.com/qiangli/yoke/git"
)

// User-declared private repositories (Sprint 845): `src fetch NAME --from
// SRC` brings a repository of the user's own into the managed layout.
//
// The tree is a REAL CLONE that bashy owns — never a symlink and never a git
// worktree of the user's checkout. It carries bashy's own branches
// (`pristine`, and `local` on first use) and exactly one remote, `upstream`,
// which is the repository's real remote. A local checkout given as SRC only
// seeds the objects (no network) and is never written to.
//
// The declaration lives where src already keeps per-repo state, the
// upstreams.json tier store: {"upstream": URL, "private": "true"}. A bare
// `src fetch NAME` keeps refusing anything off the OSS allowlist; --from is
// the explicit user declaration, and it never widens that allowlist.

const (
	// privateKey marks a tier-store record as a user-declared private repo.
	privateKey = "private"
	// upstreamRemote is the one remote a declared tree carries.
	upstreamRemote = "upstream"
)

// ShippedNames lists the example and app names the embedding shell ships
// (its starters). yoke has no view of that catalogue, so the shell supplies
// it; nil means none is mounted. FetchFrom refuses a NAME on the list: a
// user-declared tree must never shadow the copy of a shipped starter.
var ShippedNames func() []string

// reservedNames are the app trees yoke itself places under src/.
var reservedNames = []string{"console"}

var scpLikeURL = regexp.MustCompile(`^[A-Za-z0-9._-]+@[^/\\:]+:`)

// isRemoteURL reports whether s names a remote (scheme or scp-like form)
// rather than a filesystem path.
func isRemoteURL(s string) bool {
	return strings.Contains(s, "://") || scpLikeURL.MatchString(s)
}

// declaredRecord reads name's declaration from the tier store.
func declaredRecord(home, name string) (upstream string, private bool, err error) {
	m, err := configuredUpstreams(home)
	if err != nil {
		return "", false, err
	}
	tiers, err := tiersOf(m[name])
	if err != nil {
		return "", false, err
	}
	return tiers["upstream"], tiers[privateKey] == "true", nil
}

// IsPrivate reports whether name identifies a user-declared
// private repository (fetch --from). A caller about to publish from a tree
// — a public PR, an issue, a shared patch — must refuse when it is true.
//
// It fails closed: an OSS sibling is never private, but when the declaration
// store cannot be read every other name is reported private.
func IsPrivate(home, name string) bool {
	if _, err := remoteFor(name); err == nil {
		return false
	}
	if strings.Contains(name, "/") {
		alias, err := declaredAlias(home, name)
		return alias != "" || err != nil
	}
	_, private, err := declaredRecord(home, name)
	return private || err != nil
}

// fetchDeclared answers a bare `src fetch NAME` for a declared repo. Such a
// tree is not pinned to a bashy release commit, so there is nothing to fetch:
// it is a no-op when the tree is present and a refusal when it is not.
func fetchDeclared(home, name string, notices io.Writer) (msg string, declared bool, err error) {
	if _, err := remoteFor(name); err == nil {
		return "", false, nil
	}
	selector := name
	if strings.Contains(name, "/") {
		var err error
		name, err = declaredAlias(home, name)
		if err != nil {
			return "", true, err
		}
		if name == "" {
			return "", false, nil
		}
	}
	up, private, rerr := declaredRecord(home, name)
	if rerr != nil || !private {
		return "", false, nil
	}
	dest, _, err := resolveCheckoutWithNotices(home, selector, true, notices)
	if err != nil {
		if errors.Is(err, errCheckoutMissing) {
			err = fmt.Errorf("%w. Fix: bashy src fetch %s --from <url-or-checkout>", err, name)
		}
		return "", true, err
	}
	if up == "" {
		return fmt.Sprintf("%s is your private repo; no upstream configured", dest), true, nil
	}
	return fmt.Sprintf("%s is your private repo (upstream %s); nothing to fetch — move it with: bashy src upgrade %s <commit>",
		dest, up, name), true, nil
}

// declarable validates NAME and checks for an existing declaration or checkout.
// Every refusal names the cause and a command that gets past it.
func declarable(home, name string) error {
	retry := "bashy src fetch <other-name> --from <url-or-checkout>"
	if !validCheckoutPart(name) || strings.HasPrefix(name, "-") {
		return fmt.Errorf("src: invalid repo name %q: it becomes one directory under $BASHY_HOME/src, so it cannot be empty, start with '.' or '-', or contain a slash or whitespace. Fix: %s", name, retry)
	}
	siblings := append(AllowedRepos(), manifestRepos()...)
	for _, n := range siblings {
		if strings.EqualFold(n, name) {
			return fmt.Errorf("src: %q is the bashy OSS sibling %s, so it cannot name a repository of your own. Fix: fetch the sibling with `bashy src fetch %s`, or choose another name: %s", name, n, n, retry)
		}
	}
	shipped := append([]string(nil), reservedNames...)
	if ShippedNames != nil {
		shipped = append(shipped, ShippedNames()...)
	}
	for _, n := range shipped {
		if strings.EqualFold(n, name) {
			return fmt.Errorf("src: %q is a shipped example or app name; a copy of it lives at that path under $BASHY_HOME/src. Fix: choose another name: %s", name, retry)
		}
	}
	root := SrcDir(home)
	candidates := []string{filepath.Join(root, name), filepath.Join(root, "local", name)}
	up, private, err := declaredRecord(home, name)
	if err != nil {
		return fmt.Errorf("src: cannot read the declared repos in %s: %v. Fix: repair or remove that file, then `bashy src upstream show yoke` to confirm it reads", upstreamPath(home), err)
	}
	if private {
		candidates = append(candidates, filepath.Join(root, filepath.FromSlash(checkoutPath(name, up))))
	}
	for _, candidate := range candidates {
		if _, err := os.Lstat(candidate); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		if private {
			return fmt.Errorf("src: %s already exists: %q is already declared as your private repo (upstream %s). Fix: inspect it with `bashy src status %s` and move it with `bashy src upgrade %s <commit>`, or choose another name: %s", candidate, name, up, name, name, retry)
		}
		return fmt.Errorf("src: %s already exists and was not declared with --from; it is never overwritten. Fix: inspect it with `bashy src status %s`, or choose another name: %s", candidate, name, retry)
	}
	if up != "" && !private {
		return fmt.Errorf("src: an app named %q already has a promotion upstream (%s). Fix: choose another name: %s", name, up, retry)
	}
	return nil
}

// seedInfo is what a local seed checkout contributes besides its objects.
type seedInfo struct {
	// upstream is the URL of the seed's own upstream remote, or "".
	upstream string
	// tracked is the upstream default-branch tip as the seed last saw it
	// (a remote-tracking ref), or "".
	tracked string
	// dirty counts uncommitted entries in the seed's worktree.
	dirty int
}

// inspectSeed reads a local seed checkout without writing to it.
func inspectSeed(name, path string) (seedInfo, error) {
	var info seedInfo
	r, err := gogit.PlainOpen(path)
	if err != nil {
		return info, fmt.Errorf("src: seed %s is not a git repository (%v). Fix: pass the root of a git checkout, or clone from the remote instead: bashy src fetch %s --from <url>", path, err, name)
	}
	head, err := r.Head()
	if err != nil {
		return info, fmt.Errorf("src: seed %s has no commit to clone (%v). Fix: commit in the seed first, or clone from the remote instead: bashy src fetch %s --from <url>", path, err, name)
	}
	cfg, err := r.Config()
	if err != nil {
		return info, fmt.Errorf("src: read the seed's git config at %s: %v. Fix: clone from the remote instead: bashy src fetch %s --from <url>", path, err, name)
	}
	var branch *config.Branch
	if head.Name().IsBranch() {
		branch = cfg.Branches[head.Name().Short()]
	}
	remote := ""
	switch {
	case branch != nil && cfg.Remotes[branch.Remote] != nil:
		remote = branch.Remote
	case cfg.Remotes["origin"] != nil:
		remote = "origin"
	case len(cfg.Remotes) == 1:
		for n := range cfg.Remotes {
			remote = n
		}
	}
	if remote != "" {
		if urls := cfg.Remotes[remote].URLs; len(urls) > 0 {
			info.upstream = urls[0]
			if !isRemoteURL(info.upstream) && !filepath.IsAbs(info.upstream) {
				info.upstream = filepath.Join(path, info.upstream)
			}
		}
		if ref, err := r.Reference(plumbing.NewRemoteHEADReferenceName(remote), true); err == nil {
			info.tracked = ref.Hash().String()
		} else if head.Name().IsBranch() {
			// No remote HEAD recorded: the branch the seed's own branch
			// tracks, else the remote branch of the same name.
			on := head.Name().Short()
			if branch != nil && branch.Remote == remote && branch.Merge != "" {
				on = branch.Merge.Short()
			}
			if ref, err := r.Reference(plumbing.NewRemoteReferenceName(remote, on), true); err == nil {
				info.tracked = ref.Hash().String()
			}
		}
	}
	// A bare seed has no worktree; a status failure only loses the note.
	if _, err := r.Worktree(); err == nil {
		if _, entries, err := ygit.Status(path); err == nil {
			info.dirty = len(entries)
		}
	}
	return info, nil
}

// sameRemote compares two remote URLs ignoring a trailing slash, a trailing
// .git, and case.
func sameRemote(a, b string) bool {
	norm := func(s string) string {
		return strings.ToLower(strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(s), "/"), ".git"))
	}
	return norm(a) == norm(b)
}

// FetchFrom declares a repository of the user's own and clones it to
// the remote path, or src/local/<name> for a local source, recorded as private.
//
// from is a URL or a local checkout path. A URL is cloned with the user's
// own git credentials and is the upstream unless upstream names another. A
// local checkout only SEEDS the clone — its commits are copied without any
// network, and it is never modified; the clone's upstream is then the
// checkout's own upstream remote, or upstream when given.
//
// The result is a tree bashy owns: `pristine` at the upstream default-branch
// tip (for a seed: the tip the seed last saw, else the seed's HEAD), `local`
// at the seed's HEAD when it carries commits past that tip, and the
// remote `upstream` when available. No other branch, remote or tracking config survives
// from the clone. Upgrade moves pristine later.
//
// It refuses, before anything is written, a name that collides with an OSS
// sibling, a shipped example or app, or an existing tree; a seed that is not
// a git repository. A seed with uncommitted changes is accepted, and the
// result says so.
func FetchFrom(home, name, from, upstream string) (string, error) {
	if home == "" {
		home = Home()
	}
	from, upstream = strings.TrimSpace(from), strings.TrimSpace(upstream)
	if from == "" {
		return "", fmt.Errorf("src: fetch --from needs a URL or a local checkout path. Fix: bashy src fetch %s --from <url-or-checkout>", name)
	}
	if err := declarable(home, name); err != nil {
		return "", err
	}

	var err error
	origin := from
	var seed seedInfo
	seeded := !isRemoteURL(from)
	if seeded {
		if origin, err = filepath.Abs(from); err != nil {
			return "", err
		}
		if seed, err = inspectSeed(name, origin); err != nil {
			return "", err
		}
		switch {
		case upstream == "":
			upstream = seed.upstream
		case !sameRemote(upstream, seed.upstream):
			// The seed tracked some other remote: its remote-tracking tip
			// says nothing about the declared upstream.
			seed.tracked = ""
		}
	} else if upstream == "" {
		upstream = from
	}
	if upstream != "" && !isRemoteURL(upstream) {
		if upstream, err = filepath.Abs(upstream); err != nil {
			return "", err
		}
	}
	if remoteCheckoutPath(upstream) == dhntBashyCheckout {
		return "", fmt.Errorf("src: %s is the public OSS sibling bashy. Fix: bashy src fetch %s", upstream, dhntBashyCheckout)
	}
	for _, n := range AllowedRepos() {
		if sameRemote(upstream, allowedRepos[n]) || remoteCheckoutPath(upstream) == remoteCheckoutPath(allowedRepos[n]) {
			return "", fmt.Errorf("src: %s is the public OSS sibling %s, not a repository of your own; it is never recorded as private. Fix: bashy src fetch %s", upstream, n, n)
		}
	}
	if !seeded && Offline() && !strings.HasPrefix(from, "file://") {
		return "", fmt.Errorf("src: BASHY_OFFLINE=1 forbids cloning %s. Fix: seed from a local checkout instead: bashy src fetch %s --from <checkout> --upstream %s", from, name, upstream)
	}

	rel := checkoutPath(name, upstream)
	if err := checkLayoutParents(SrcDir(home), rel); err != nil {
		return "", err
	}
	dest := filepath.Join(SrcDir(home), filepath.FromSlash(rel))
	if err := requireVacant(dest); err != nil {
		return "", fmt.Errorf("%w. Fix: inspect it with bashy src status %s", err, name)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dest), ".fetch-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)

	// Record the declaration BEFORE the tree exists: a tree that is present
	// but unrecorded would read as not private. A failure below removes both.
	if err := writeTiers(home, name, map[string]string{"upstream": upstream, privateKey: "true"}); err != nil {
		return "", fmt.Errorf("src: record %s as a private repo in %s: %v. Fix: make $BASHY_HOME/src writable, then rerun: bashy src fetch %s --from %s", name, upstreamPath(home), err, name, from)
	}
	fail := func(err error) (string, error) {
		_ = writeTiers(home, name, map[string]string{"upstream": "", privateKey: ""})
		return "", err
	}
	if _, err := ygit.Clone(ygit.CloneOptions{URL: origin, Path: tmp}); err != nil {
		if seeded {
			return fail(fmt.Errorf("src: clone %s from seed %s: %v. Fix: check out a branch with at least one commit in the seed, or clone from the remote instead: bashy src fetch %s --from %s", name, origin, err, name, upstream))
		}
		return fail(fmt.Errorf("src: clone %s from %s: %v. Fix: check the URL and your git credentials (GITHUB_TOKEN or GIT_TOKEN for https, your ssh agent for ssh), or seed from a local checkout: bashy src fetch %s --from <checkout> --upstream %s", name, origin, err, name, upstream))
	}
	rev, err := ygit.RevParse(ygit.RevParseOptions{RepoPath: tmp})
	if err != nil {
		return fail(fmt.Errorf("src: verify the clone of %s: %v. Fix: rerun: bashy src fetch %s --from %s", name, err, name, from))
	}
	head, pristine := rev.Hash, rev.Hash
	if seed.tracked != "" && seed.tracked != head {
		// The seed is ahead of its upstream: pristine is the upstream tip
		// and the seed's own commits ride on local.
		if anc, err := ygit.IsAncestor(tmp, seed.tracked, head); err == nil && anc {
			pristine = seed.tracked
		}
	}
	if err := ownClone(tmp, head, pristine, upstream); err != nil {
		return fail(fmt.Errorf("src: set up %s as a bashy-owned tree: %v. Fix: rerun: bashy src fetch %s --from %s", name, err, name, from))
	}

	if err := os.Rename(tmp, dest); err != nil {
		return fail(fmt.Errorf("src: install checkout at %s: %w", dest, err))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "fetched %s at %s from %s (private", name, shortSHA(pristine), origin)
	if upstream != "" {
		fmt.Fprintf(&b, "; remote %s = %s", upstreamRemote, upstream)
	}
	b.WriteString(")")
	if head != pristine {
		fmt.Fprintf(&b, "\nlocal: %s — the seed's commits past the upstream tip", shortSHA(head))
	}
	if seeded {
		at := "the seed's HEAD"
		if seed.tracked != "" {
			at = "the upstream tip as the seed last saw it"
		}
		fmt.Fprintf(&b, "\nseed: %s was only read (no network); pristine is %s", origin, at)
		if seed.dirty > 0 {
			fmt.Fprintf(&b, "\nnote: the seed has %d uncommitted change(s); only commits are cloned, so they are not in %s", seed.dirty, dest)
		}
	}
	fmt.Fprintf(&b, "\nnext: bashy src branch %s <topic>; move pristine later with: bashy src upgrade %s <commit>", name, name)
	return b.String(), nil
}

// ownClone turns a fresh clone into a tree bashy owns: every branch, every
// remote-tracking ref, every remote and every branch-tracking entry the
// clone came with is dropped, then `pristine` (and `local`, when the seed
// was ahead) and the single `upstream` remote are written and pristine is
// checked out. Nothing here touches the clone's source.
func ownClone(dest, head, pristine, upstream string) error {
	// Detach first so no branch ref is checked out while refs are rewritten.
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dest, Branch: head}); err != nil {
		return err
	}
	r, err := gogit.PlainOpen(dest)
	if err != nil {
		return err
	}
	iter, err := r.References()
	if err != nil {
		return err
	}
	var drop []plumbing.ReferenceName
	if err := iter.ForEach(func(ref *plumbing.Reference) error {
		if n := ref.Name(); n.IsBranch() || n.IsRemote() {
			drop = append(drop, n)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, n := range drop {
		if err := r.Storer.RemoveReference(n); err != nil {
			return err
		}
	}
	set := func(branch, sha string) error {
		return r.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName(branch), plumbing.NewHash(sha)))
	}
	if err := set(pristineBranch, pristine); err != nil {
		return err
	}
	if head != pristine {
		if err := set(localBranch, head); err != nil {
			return err
		}
	}
	cfg, err := r.Config()
	if err != nil {
		return err
	}
	cfg.Remotes = nil
	if upstream != "" {
		cfg.Remotes = map[string]*config.RemoteConfig{
			upstreamRemote: {Name: upstreamRemote, URLs: []string{upstream}},
		}
	}
	cfg.Branches = map[string]*config.Branch{}
	if err := r.SetConfig(cfg); err != nil {
		return err
	}
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dest, Branch: pristineBranch}); err != nil {
		return err
	}
	remotes, err := r.Remotes()
	if err != nil {
		return err
	}
	if len(remotes) > 1 || len(remotes) == 1 && remotes[0].Config().Name != upstreamRemote {
		return errors.New("the clone kept a remote besides upstream")
	}
	return nil
}
