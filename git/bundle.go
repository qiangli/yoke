package git

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-git/go-billy/v5/osfs"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/go-git/go-git/v5/storage/transactional"
)

// A bundle is a read-only remote with advertised refs and a fixed pack.
type bundleSession struct {
	file          *os.File
	pack          *io.SectionReader
	refs          map[string]plumbing.Hash
	prerequisites []plumbing.Hash
	headTarget    plumbing.ReferenceName
}

func openBundle(path string) (*bundleSession, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	reader := bufio.NewReaderSize(f, 64<<10)
	signature, _ := reader.ReadSlice('\n')
	v3 := string(signature) == "# v3 git bundle\n"
	if !v3 && string(signature) != "# v2 git bundle\n" {
		f.Close()
		return nil, nil
	}
	b := &bundleSession{file: f, refs: make(map[string]plumbing.Hash)}
	offset, err := b.readHeader(reader, v3, int64(len(signature)))
	if err != nil {
		f.Close()
		return nil, err
	}
	b.pack = io.NewSectionReader(f, offset, info.Size()-offset)
	return b, nil
}

func (b *bundleSession) readHeader(r *bufio.Reader, v3 bool, offset int64) (int64, error) {
	for {
		rawLine, err := r.ReadSlice('\n')
		if err != nil {
			return 0, fmt.Errorf("read bundle header: %w", err)
		}
		offset += int64(len(rawLine))
		line := string(rawLine[:len(rawLine)-1])
		if line == "" {
			if b.headTarget != "" {
				if _, exists := b.refs[b.headTarget.String()]; !exists {
					return 0, fmt.Errorf("bundle HEAD target %q is not advertised", b.headTarget)
				}
			}
			return offset, nil
		}
		if v3 && strings.HasPrefix(line, "@") {
			switch {
			case line == "@object-format=sha1":
			case strings.HasPrefix(line, "@symref=HEAD:"):
				target := plumbing.ReferenceName(strings.TrimPrefix(line, "@symref=HEAD:"))
				if b.headTarget != "" || !target.IsBranch() || target.Validate() != nil {
					return 0, fmt.Errorf("invalid bundle HEAD symref %q", line)
				}
				b.headTarget = target
			default:
				return 0, fmt.Errorf("unsupported bundle capability %q", line)
			}
			continue
		}
		entry, prerequisite := strings.CutPrefix(line, "-")
		oid, name, hasName := strings.Cut(entry, " ")
		if !plumbing.IsHash(oid) {
			return 0, fmt.Errorf("invalid bundle object ID %q", oid)
		}
		hash := plumbing.NewHash(oid)
		if prerequisite {
			b.prerequisites = append(b.prerequisites, hash)
			continue
		}
		if !hasName || plumbing.ReferenceName(name).Validate() != nil {
			return 0, fmt.Errorf("invalid bundle reference %q", name)
		}
		if _, exists := b.refs[name]; exists {
			return 0, fmt.Errorf("duplicate bundle reference %q", name)
		}
		b.refs[name] = hash
	}
}

func bundleDefaultBranch() plumbing.ReferenceName {
	if cfg, err := globalConfigForRepo("."); err == nil && cfg.Init.DefaultBranch != "" {
		ref := plumbing.NewBranchReferenceName(cfg.Init.DefaultBranch)
		if ref.Validate() == nil {
			return ref
		}
	}
	return plumbing.Master
}

func (b *bundleSession) headBranch() plumbing.ReferenceName {
	if b.headTarget != "" {
		return b.headTarget
	}
	head, ok := b.refs[plumbing.HEAD.String()]
	if !ok {
		return ""
	}
	for _, name := range []plumbing.ReferenceName{bundleDefaultBranch(), plumbing.Master} {
		if hash, ok := b.refs[name.String()]; ok && hash == head {
			return name
		}
	}
	var branches []string
	for name, hash := range b.refs {
		if plumbing.ReferenceName(name).IsBranch() && hash == head {
			branches = append(branches, name)
		}
	}
	sort.Strings(branches)
	if len(branches) == 0 {
		return ""
	}
	return plumbing.ReferenceName(branches[0])
}

func (b *bundleSession) AdvertisedReferences() (*packp.AdvRefs, error) {
	return b.AdvertisedReferencesContext(context.Background())
}

func (b *bundleSession) AdvertisedReferencesContext(ctx context.Context) (*packp.AdvRefs, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	refs := packp.NewAdvRefs()
	branch := b.headBranch()
	for name, hash := range b.refs {
		if name == plumbing.HEAD.String() && branch != "" {
			continue
		}
		refs.References[name] = hash
	}
	if branch != "" {
		head := plumbing.NewSymbolicReference(plumbing.HEAD, branch)
		if err := refs.AddReference(head); err != nil {
			return nil, err
		}
	}
	return refs, nil
}

func (b *bundleSession) UploadPack(ctx context.Context, req *packp.UploadPackRequest) (*packp.UploadPackResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(b.prerequisites) != 0 {
		dst, ok := ctx.Value(bundleDestinationKey{}).(storer.EncodedObjectStorer)
		if !ok {
			return nil, fmt.Errorf("bundle prerequisite %s is missing", b.prerequisites[0])
		}
		pack, err := b.expandThinPack(dst)
		if err != nil {
			return nil, err
		}
		return packp.NewUploadPackResponseWithPackfile(req, pack), nil
	}
	return packp.NewUploadPackResponseWithPackfile(req, io.NopCloser(b.pack)), nil
}

func (b *bundleSession) Close() error { return b.file.Close() }

type bundleDestinationKey struct{}

// bundleFetchContext gives a thin bundle access to pre-existing delta bases.
// Ordinary transports ignore this value.
func bundleFetchContext(dst storer.EncodedObjectStorer) context.Context {
	return context.WithValue(context.Background(), bundleDestinationKey{}, dst)
}

type expandedBundlePack struct {
	*os.File
	release func()
}

func (p *expandedBundlePack) Close() error {
	err := p.File.Close()
	p.release()
	return err
}

// Decode the thin pack against the destination's bases. Feed a self-contained
// pack back to the normal fetch pipeline after the entire bundle verifies.
func (b *bundleSession) expandThinPack(dst storer.EncodedObjectStorer) (_ *expandedBundlePack, err error) {
	dir, release, err := filesystem.TemporaryDirectory("", "yoke-bundle-")
	if err != nil {
		return nil, err
	}
	var file *os.File
	defer func() {
		if err != nil {
			if file != nil {
				_ = file.Close()
			}
			release()
		}
	}()

	objects := filesystem.NewStorage(osfs.New(dir), cache.NewObjectLRUDefault())
	if err := b.importPack(transactional.NewObjectStorage(dst, objects)); err != nil {
		return nil, err
	}
	iter, err := objects.IterEncodedObjects(plumbing.AnyObject)
	if err != nil {
		return nil, err
	}
	var hashes []plumbing.Hash
	if err := iter.ForEach(func(obj plumbing.EncodedObject) error {
		hashes = append(hashes, obj.Hash())
		return nil
	}); err != nil {
		return nil, err
	}
	file, err = os.CreateTemp(dir, "*.pack")
	if err != nil {
		return nil, err
	}
	if _, err := packfile.NewEncoder(file, objects, false).Encode(hashes, 0); err != nil {
		return nil, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return &expandedBundlePack{File: file, release: release}, nil
}

func (b *bundleSession) importPack(dst storer.EncodedObjectStorer) error {
	for _, hash := range b.prerequisites {
		if err := dst.HasEncodedObject(hash); err != nil {
			return fmt.Errorf("bundle prerequisite %s: %w", hash, err)
		}
	}

	// A thin bundle can contain deltas against objects already in dst.
	// Decode these into the object store instead of installing a thin pack.
	parser, err := packfile.NewParserWithStorage(packfile.NewScanner(b.pack), dst)
	if err != nil {
		return err
	}
	checksum, err := parser.Parse()
	if err != nil {
		return fmt.Errorf("unpack bundle: %w", err)
	}
	if checksum.IsZero() {
		return errors.New("bundle pack is missing its checksum")
	}
	for name, hash := range b.refs {
		if err := dst.HasEncodedObject(hash); err != nil {
			return fmt.Errorf("bundle reference %s: %w", name, err)
		}
	}
	return nil
}

// Exec has its own working directory, which may differ from the process cwd.
func bundleURLFromDir(dir, source string) string {
	if filepath.IsAbs(source) || strings.Contains(source, ":") {
		return source
	}
	// A relative local source (a bundle file or a repository directory) is
	// relative to the repository the command runs in, as it is for git.
	return filepath.Join(dir, source)
}

func cloneDefaultPath(source string) string {
	base := filepath.Base(source)
	if strings.HasSuffix(base, ".bundle") {
		if ep, err := transport.NewEndpoint(source); err == nil && ep.Protocol == "file" {
			if bundle, _ := openBundle(ep.Path); bundle != nil {
				bundle.Close()
				return strings.TrimSuffix(base, ".bundle")
			}
		}
	}
	return strings.TrimSuffix(base, ".git")
}

// plainClone keeps bundle-only conventions at the local transport boundary.
func plainClone(path string, opts *gogit.CloneOptions) (*gogit.Repository, error) {
	ep, err := transport.NewEndpoint(opts.URL)
	if err != nil || ep.Protocol != "file" {
		return gogit.PlainClone(path, false, opts)
	}
	b, err := openBundle(ep.Path)
	if err != nil {
		return nil, err
	}
	if b == nil {
		return gogit.PlainClone(path, false, opts)
	}
	defer b.Close()

	entries, err := os.ReadDir(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(entries) != 0 {
		return nil, fmt.Errorf("clone destination %q is not empty", path)
	}

	options := *opts
	options.URL = ep.Path
	if options.ReferenceName.IsBranch() {
		if _, exists := b.refs[options.ReferenceName.String()]; !exists {
			tag := plumbing.NewTagReferenceName(options.ReferenceName.Short())
			if _, exists := b.refs[tag.String()]; exists {
				options.ReferenceName = tag
			}
		}
	}
	if options.ReferenceName == "" || options.ReferenceName == plumbing.HEAD {
		branch := bundleDefaultBranch()
		head, hasHEAD := b.refs[plumbing.HEAD.String()]
		switch {
		case hasHEAD && len(b.refs) == 1:
			// A bundle with only HEAD has no branch or tag for the default fetch.
			return b.cloneWithoutBranch(path, &options, branch, head, os.IsNotExist(err))
		case !hasHEAD && b.headTarget == "":
			if _, exists := b.refs[branch.String()]; !exists {
				return b.cloneWithoutBranch(path, &options, branch, plumbing.ZeroHash, os.IsNotExist(err))
			}
			options.ReferenceName = branch
		}
	}

	repo, err := gogit.PlainClone(path, false, &options)
	if err != nil {
		return nil, err
	}
	if branch := b.headBranch(); branch != "" {
		target := plumbing.NewRemoteReferenceName(options.RemoteName, branch.Short())
		if _, err := repo.Reference(target, false); err == nil {
			name := plumbing.NewRemoteHEADReferenceName(options.RemoteName)
			if err := repo.Storer.SetReference(plumbing.NewSymbolicReference(name, target)); err != nil {
				return nil, err
			}
		}
	}
	return repo, nil
}

func (b *bundleSession) cloneWithoutBranch(path string, opts *gogit.CloneOptions, branch plumbing.ReferenceName, head plumbing.Hash, newDir bool) (_ *gogit.Repository, err error) {
	if err = os.MkdirAll(path, 0o755); err != nil {
		return nil, err
	}
	dotGit := filepath.Join(path, ".git")
	if err = os.Mkdir(dotGit, 0o755); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dotGit)
			if newDir {
				_ = os.Remove(path)
			}
		}
	}()
	repo, err := gogit.PlainInitWithOptions(path, &gogit.PlainInitOptions{
		InitOptions: gogit.InitOptions{DefaultBranch: branch},
	})
	if err != nil {
		return nil, err
	}
	remote, err := repo.CreateRemote(&config.RemoteConfig{Name: gogit.DefaultRemoteName, URLs: []string{opts.URL}})
	if err != nil {
		return nil, err
	}
	if !head.IsZero() {
		if err := b.importPack(repo.Storer); err != nil {
			return nil, err
		}
		if opts.NoCheckout {
			return repo, repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, head))
		}
		worktree, err := repo.Worktree()
		if err != nil {
			return nil, err
		}
		check := opts.BeforeCheckout
		if check == nil {
			check = checkCloneTree
		}
		if err := check(repo, worktree, head); err != nil {
			return nil, err
		}
		if err := worktree.Checkout(&gogit.CheckoutOptions{Hash: head}); err != nil {
			return nil, err
		}
		return repo, nil
	}
	err = remote.Fetch(&gogit.FetchOptions{Tags: gogit.AllTags, Depth: opts.Depth, Progress: opts.Progress})
	if err != nil && !errors.Is(err, gogit.NoErrAlreadyUpToDate) {
		return nil, err
	}
	return repo, nil
}
