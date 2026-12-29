package git

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-git/go-billy/v5"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// FETCH_HEAD, per git-fetch(1): "The names of refs that are fetched,
// together with the object names they point at, are written to
// .git/FETCH_HEAD." One line per fetched ref:
//
//	<oid> TAB [not-for-merge] TAB <note> of <url>
//
// written on every successful fetch — including one that brought nothing
// new — so `git fetch origin X && git rev-parse FETCH_HEAD` works.

// fetchHeadRef is one entry of a fetch's ref map: the remote ref that was
// fetched and whether git-pull would merge it.
type fetchHeadRef struct {
	name  plumbing.ReferenceName // remote-side name ("HEAD" for HEAD)
	hash  plumbing.Hash
	merge bool
}

// fetchTempNamespace holds refs a fetch needs only as a landing spot for
// a refspec with no destination (go-git requires one); they are deleted
// once FETCH_HEAD records the objects.
const fetchTempNamespace = "refs/yoke-fetch-head/"

// remoteRefDWIM resolves a short source name the way git matches a fetch
// refspec's source against the remote's advertisement (ref_rev_parse_rules).
func remoteRefDWIM(adv map[plumbing.ReferenceName]plumbing.Hash, src string) (plumbing.ReferenceName, bool) {
	for _, rule := range []string{"%s", "refs/%s", "refs/tags/%s", "refs/heads/%s", "refs/remotes/%s", "refs/remotes/%s/HEAD"} {
		n := plumbing.ReferenceName(fmt.Sprintf(rule, src))
		if _, ok := adv[n]; ok {
			return n, true
		}
	}
	return "", false
}

// fetchHeadNote renders the "<kind> '<what>' of " prefix of a line.
func fetchHeadNote(name plumbing.ReferenceName) string {
	n := name.String()
	switch {
	case n == "HEAD":
		return ""
	case strings.HasPrefix(n, "refs/heads/"):
		return "branch '" + strings.TrimPrefix(n, "refs/heads/") + "' of "
	case strings.HasPrefix(n, "refs/tags/"):
		return "tag '" + strings.TrimPrefix(n, "refs/tags/") + "' of "
	case strings.HasPrefix(n, "refs/remotes/"):
		return "remote-tracking branch '" + strings.TrimPrefix(n, "refs/remotes/") + "' of "
	}
	return "'" + n + "' of "
}

// fetchHeadURL shortens a remote URL as git does for FETCH_HEAD: trailing
// slashes and a ".git" suffix are dropped and credentials are removed.
func fetchHeadURL(u string) string {
	if strings.Contains(u, "://") {
		if p, err := url.Parse(u); err == nil && p.User != nil {
			p.User = nil
			u = p.String()
		}
	}
	u = strings.TrimRight(u, "/")
	if len(u) > 4 && strings.HasSuffix(u, ".git") {
		u = strings.TrimSuffix(u, ".git")
	}
	return u
}

// formatFetchHead renders the ref map: for-merge entries first, then the
// not-for-merge ones, each group in ref-map order.
func formatFetchHead(refs []fetchHeadRef, remoteURL string) string {
	u := fetchHeadURL(remoteURL)
	var b strings.Builder
	for _, wantMerge := range []bool{true, false} {
		for _, rf := range refs {
			if rf.merge != wantMerge {
				continue
			}
			marker := ""
			if !rf.merge {
				marker = "not-for-merge"
			}
			fmt.Fprintf(&b, "%s\t%s\t%s%s\n", rf.hash, marker, fetchHeadNote(rf.name), u)
		}
	}
	return b.String()
}

// writeFetchHead writes (or, for --append, appends to) FETCH_HEAD in the
// repository's git dir — the per-worktree one for a linked worktree.
func writeFetchHead(r *gogit.Repository, content string, appendMode bool) error {
	st, ok := r.Storer.(*filesystem.Storage)
	if !ok {
		return nil // in-memory storage has no FETCH_HEAD
	}
	var fs billy.Filesystem = st.Filesystem()
	flag := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if appendMode {
		flag = os.O_WRONLY | os.O_CREATE | os.O_APPEND
	}
	f, err := fs.OpenFile("FETCH_HEAD", flag, 0o644)
	if err != nil {
		return fmt.Errorf("FETCH_HEAD: %w", err)
	}
	if _, err := f.Write([]byte(content)); err != nil {
		f.Close()
		return fmt.Errorf("FETCH_HEAD: %w", err)
	}
	return f.Close()
}

// fetchPlan is what Fetch hands go-git plus the ref map it records.
type fetchPlan struct {
	refs     []fetchHeadRef
	specs    []config.RefSpec // nil: the remote's configured refspecs
	temps    []plumbing.ReferenceName
	autoTags bool
}

// planFetch builds git's ref map (builtin/fetch.c get_ref_map) from the
// remote's advertisement:
//   - command-line refspecs: every matched ref is for-merge; a source with
//     no destination updates only FETCH_HEAD (plus the remote-tracking ref
//     a configured remote's fetch refspec maps it to); tags are followed
//     only when some refspec has a destination;
//   - none, configured remote: the configured refspecs, not-for-merge,
//     except the current branch's branch.<name>.merge (or, without merge
//     config, the first non-glob refspec's ref);
//   - none, URL/path: the remote's HEAD, for-merge.
func planFetch(r *gogit.Repository, remoteName string, cfgRemote *config.RemoteConfig, advList []*plumbing.Reference, cliSpecs []string, tags bool) (*fetchPlan, error) {
	adv := map[plumbing.ReferenceName]plumbing.Hash{}
	var headTarget plumbing.ReferenceName
	var names []plumbing.ReferenceName
	for _, ref := range advList {
		if strings.HasSuffix(ref.Name().String(), "^{}") {
			continue // peeled annotated-tag entry, not a ref
		}
		if ref.Type() == plumbing.HashReference {
			adv[ref.Name()] = ref.Hash()
			if ref.Name() != plumbing.HEAD {
				names = append(names, ref.Name())
			}
		}
	}
	for _, ref := range advList {
		if ref.Name() == plumbing.HEAD && ref.Type() == plumbing.SymbolicReference {
			headTarget = ref.Target()
			if h, ok := adv[headTarget]; ok {
				adv[plumbing.HEAD] = h
			}
		}
	}
	sort.Slice(names, func(i, j int) bool { return names[i] < names[j] })

	p := &fetchPlan{}
	seen := map[plumbing.ReferenceName]bool{}
	add := func(n plumbing.ReferenceName, merge bool) {
		if seen[n] {
			return
		}
		seen[n] = true
		p.refs = append(p.refs, fetchHeadRef{name: n, hash: adv[n], merge: merge})
	}
	// fetchable maps a ref-map name to the remote ref go-git can fetch.
	fetchable := func(n plumbing.ReferenceName) (plumbing.ReferenceName, error) {
		if n != plumbing.HEAD {
			return n, nil
		}
		if headTarget == "" {
			return "", fmt.Errorf("remote HEAD is detached")
		}
		return headTarget, nil
	}
	// landing gives a destination-less source somewhere to land.
	landing := func(n plumbing.ReferenceName) error {
		src, err := fetchable(n)
		if err != nil {
			return err
		}
		if cfgRemote != nil {
			for _, cs := range cfgRemote.Fetch {
				if cs.Match(src) {
					// git's opportunistic remote-tracking update.
					spec := config.RefSpec(src.String() + ":" + cs.Dst(src).String())
					if cs.IsForceUpdate() {
						spec = "+" + spec
					}
					p.specs = append(p.specs, spec)
					return nil
				}
			}
		}
		tmp := plumbing.ReferenceName(fmt.Sprintf("%s%d", fetchTempNamespace, len(p.temps)))
		p.temps = append(p.temps, tmp)
		p.specs = append(p.specs, config.RefSpec("+"+src.String()+":"+tmp.String()))
		return nil
	}

	switch {
	case len(cliSpecs) > 0:
		p.specs = []config.RefSpec{}
		for _, raw := range cliSpecs {
			force := strings.HasPrefix(raw, "+")
			body := strings.TrimPrefix(raw, "+")
			src, dst, hasColon := strings.Cut(body, ":")
			if strings.Contains(src, "*") {
				spec := config.RefSpec(normalizeFetchRefSpec(raw))
				if err := spec.Validate(); err != nil {
					return nil, fmt.Errorf("invalid refspec %q: %w", raw, err)
				}
				for _, n := range names {
					if spec.Match(n) {
						add(n, true)
					}
				}
				p.specs = append(p.specs, spec)
				p.autoTags = true
				continue
			}
			n, ok := remoteRefDWIM(adv, src)
			if !ok {
				return nil, fmt.Errorf("couldn't find remote ref %s", src)
			}
			add(n, true)
			if hasColon && dst != "" {
				from, err := fetchable(n)
				if err != nil {
					return nil, err
				}
				if !strings.HasPrefix(dst, "refs/") {
					if strings.HasPrefix(from.String(), "refs/tags/") {
						dst = "refs/tags/" + dst
					} else {
						dst = "refs/heads/" + dst
					}
				}
				spec := from.String() + ":" + dst
				if force {
					spec = "+" + spec
				}
				p.specs = append(p.specs, config.RefSpec(spec))
				p.autoTags = true
				continue
			}
			if err := landing(n); err != nil {
				return nil, err
			}
		}
	case cfgRemote != nil:
		var mergeSrc plumbing.ReferenceName
		hasMerge := false
		if head, err := r.Head(); err == nil && head.Name().IsBranch() {
			if cfg, err := r.Config(); err == nil {
				if b, ok := cfg.Branches[head.Name().Short()]; ok && b.Merge != "" {
					hasMerge = true
					if b.Remote == remoteName {
						mergeSrc = b.Merge
					}
				}
			}
		}
		for i, cs := range cfgRemote.Fetch {
			before := len(p.refs)
			for _, n := range names {
				if cs.Match(n) {
					add(n, false)
				}
			}
			if !cs.IsDelete() {
				p.autoTags = true
			}
			if i == 0 && !hasMerge && !cs.IsWildcard() && len(p.refs) > before {
				p.refs[before].merge = true
			}
		}
		if mergeSrc != "" {
			if _, ok := adv[mergeSrc]; ok {
				found := false
				for i := range p.refs {
					if p.refs[i].name == mergeSrc {
						p.refs[i].merge = true
						found = true
					}
				}
				if !found {
					// Outside the configured refspecs: fetch it too.
					p.specs = append([]config.RefSpec{}, cfgRemote.Fetch...)
					add(mergeSrc, true)
					tmp := plumbing.ReferenceName(fetchTempNamespace + "0")
					p.temps = append(p.temps, tmp)
					p.specs = append(p.specs, config.RefSpec("+"+mergeSrc.String()+":"+tmp.String()))
				}
			}
		}
	default:
		if _, ok := adv[plumbing.HEAD]; !ok {
			return nil, fmt.Errorf("couldn't find remote ref HEAD")
		}
		p.specs = []config.RefSpec{}
		add(plumbing.HEAD, true)
		if err := landing(plumbing.HEAD); err != nil {
			return nil, err
		}
	}
	if tags {
		for _, n := range names {
			if n.IsTag() {
				add(n, false)
			}
		}
	}
	return p, nil
}

// followTags is git's tag auto-following (find_non_local_tags): every
// advertised tag not present locally whose (peeled) object is now in the
// repository is created, fetching the tag object itself when it is an
// annotated tag. It returns the created tags in name order.
func followTags(r *gogit.Repository, rem *gogit.Remote, fo *gogit.FetchOptions, advList []*plumbing.Reference) ([]fetchHeadRef, error) {
	peeled := map[plumbing.ReferenceName]plumbing.Hash{}
	for _, ref := range advList {
		if n := ref.Name().String(); strings.HasSuffix(n, "^{}") && ref.Type() == plumbing.HashReference {
			peeled[plumbing.ReferenceName(strings.TrimSuffix(n, "^{}"))] = ref.Hash()
		}
	}
	var out []fetchHeadRef
	var missing []config.RefSpec
	for _, ref := range advList {
		name := ref.Name()
		if !name.IsTag() || ref.Type() != plumbing.HashReference || strings.HasSuffix(name.String(), "^{}") {
			continue
		}
		if _, err := r.Storer.Reference(name); err == nil {
			continue // already local: git leaves it alone
		}
		target := ref.Hash()
		if p, ok := peeled[name]; ok {
			target = p
		}
		if _, err := r.Storer.EncodedObject(plumbing.AnyObject, target); err != nil {
			continue // points outside what we have
		}
		if _, err := r.Storer.EncodedObject(plumbing.AnyObject, ref.Hash()); err != nil {
			missing = append(missing, config.RefSpec(name.String()+":"+name.String()))
		} else if err := r.Storer.SetReference(plumbing.NewHashReference(name, ref.Hash())); err != nil {
			return nil, err
		}
		out = append(out, fetchHeadRef{name: name, hash: ref.Hash()})
	}
	if len(missing) > 0 {
		// Backfill annotated tag objects (git's second, include-tag fetch).
		bf := *fo
		bf.RefSpecs, bf.Tags = missing, gogit.NoTags
		if err := rem.Fetch(&bf); err != nil && !errors.Is(err, gogit.NoErrAlreadyUpToDate) {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

// isRelativeLocalPath reports whether a fetch source is a relative
// filesystem path rather than a URL, an scp-like "host:path", or an
// absolute path.
func isRelativeLocalPath(s string) bool {
	if s == "" || strings.Contains(s, "://") || filepath.IsAbs(s) {
		return false
	}
	if i := strings.Index(s, ":"); i > 0 && !strings.ContainsAny(s[:i], `/\`) {
		return false // scp-like
	}
	return true
}
