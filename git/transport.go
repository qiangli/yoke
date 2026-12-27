package git

import (
	"context"
	"fmt"
	gogit "github.com/go-git/go-git/v5"
	"io"
	"path/filepath"
	"strings"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	"github.com/go-git/go-git/v5/plumbing/transport/server"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// go-git's stock "file" transport shells out to the git-upload-pack /
// git-receive-pack binaries — exactly the system-git dependency this
// package exists to avoid. Replace it with go-git's in-process server
// so clone/fetch/pull/push against local filesystem paths stay pure Go
// (Windows hosts with no git installed included).
//
// The replacement is process-wide via client.InstallProtocol — anything
// else in the embedding process using go-git against "file" remotes
// observes the swap too (and gets the same pure-Go guarantee).
func init() {
	loader := dotGitLoader{base: osfs.New("")}
	client.InstallProtocol("file", &localTransport{
		inner:  server.NewClient(loader),
		loader: loader,
	})
}

// dotGitLoader resolves a transport endpoint path to a repository
// storer. Unlike server.DefaultLoader it serves non-bare repositories
// too: when the path has a .git subdirectory it chroots into it, so a
// normal worktree clone can be used as a remote.
type dotGitLoader struct{ base billy.Filesystem }

func (l dotGitLoader) Load(ep *transport.Endpoint) (storer.Storer, error) {
	fs, err := l.base.Chroot(ep.Path)
	if err != nil {
		return nil, err
	}
	if fi, err := fs.Stat(".git"); err == nil {
		if fi.IsDir() {
			if fs, err = fs.Chroot(".git"); err != nil {
				return nil, err
			}
		} else if dir, ok := gitdirFile(fs, ep.Path); ok {
			// Submodule checkouts and linked worktrees carry a .git FILE
			// ("gitdir: <path>") pointing at the real repository.
			if fs, err = l.base.Chroot(dir); err != nil {
				return nil, err
			}
		}
	}
	if _, err := fs.Stat("config"); err != nil {
		return nil, transport.ErrRepositoryNotFound
	}
	return filesystem.NewStorage(fs, cache.NewObjectLRUDefault()), nil
}

// gitdirFile resolves a ".git" file's "gitdir:" line, relative to the
// checkout at path when it is not absolute.
func gitdirFile(fs billy.Filesystem, path string) (string, bool) {
	f, err := fs.Open(".git")
	if err != nil {
		return "", false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", false
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return "", false
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(path, dir)
	}
	return dir, true
}

// localTransport normalizes detached HEAD advertisements and wraps the
// in-process server's negotiation: it errors with "object not found" when the client
// advertises a "have" the server doesn't know (a local-only commit —
// e.g. fetching into a repo that is ahead of or diverged from the
// remote). Real git servers ignore unknown haves; do the same by
// filtering them against the remote's object store before delegating.
type localTransport struct {
	inner  transport.Transport
	loader server.Loader
}

func (t *localTransport) NewUploadPackSession(ep *transport.Endpoint, auth transport.AuthMethod) (transport.UploadPackSession, error) {
	if bundle, err := openBundle(ep.Path); err != nil || bundle != nil {
		if err != nil {
			return nil, err
		}
		return bundle, nil
	}
	s, err := t.inner.NewUploadPackSession(ep, auth)
	if err != nil {
		return nil, err
	}
	sto, err := t.loader.Load(ep)
	if err != nil {
		return nil, err
	}
	return &havesFilterSession{UploadPackSession: s, storer: sto}, nil
}

func (t *localTransport) NewReceivePackSession(ep *transport.Endpoint, auth transport.AuthMethod) (transport.ReceivePackSession, error) {
	repo, err := gogit.PlainOpen(ep.Path)
	if err != nil {
		return nil, err
	}
	cfg, err := repo.Config()
	if err != nil {
		return nil, err
	}
	session, err := t.inner.NewReceivePackSession(ep, auth)
	if err != nil || cfg.Core.IsBare {
		return session, err
	}
	return &worktreeReceiveSession{session, repo}, nil
}

type worktreeReceiveSession struct {
	transport.ReceivePackSession
	repo *gogit.Repository
}

func (s *worktreeReceiveSession) ReceivePack(ctx context.Context, req *packp.ReferenceUpdateRequest) (*packp.ReportStatus, error) {
	head, err := s.repo.Reference(plumbing.HEAD, false)
	if err != nil {
		return nil, err
	}
	wt, _ := s.repo.Worktree()
	for _, cmd := range req.Commands {
		_, other := branchUsedByOtherWorktree(wt, cmd.Name)
		if cmd.Name == head.Target() || other {
			return nil, fmt.Errorf("refusing to update checked out branch: %s", cmd.Name)
		}
	}
	return s.ReceivePackSession.ReceivePack(ctx, req)
}

type havesFilterSession struct {
	transport.UploadPackSession
	storer storer.Storer
}

func (s *havesFilterSession) AdvertisedReferences() (*packp.AdvRefs, error) {
	return s.AdvertisedReferencesContext(context.Background())
}

func (s *havesFilterSession) AdvertisedReferencesContext(ctx context.Context) (*packp.AdvRefs, error) {
	refs, err := s.UploadPackSession.AdvertisedReferencesContext(ctx)
	if err != nil {
		return nil, err
	}
	// The in-process server includes a detached HEAD in References as a
	// hash, as well as in Head. AllReferences interprets Head as a request
	// to guess a branch: it finds the HEAD hash itself and creates the
	// cycle HEAD -> HEAD. Keep the explicit hash reference and suppress
	// that inference. Symbolic HEADs are absent from References and retain
	// their normal symref advertisement. No source refs are changed.
	if _, detached := refs.References[plumbing.HEAD.String()]; detached {
		refs.Head = nil
	}
	return refs, nil
}

func (s *havesFilterSession) UploadPack(ctx context.Context, req *packp.UploadPackRequest) (*packp.UploadPackResponse, error) {
	known := req.Haves[:0]
	for _, h := range req.Haves {
		if err := s.storer.HasEncodedObject(h); err == nil {
			known = append(known, h)
		}
	}
	req.Haves = known
	return s.UploadPackSession.UploadPack(ctx, req)
}

// InstalledFileTransportIsPureGo reports whether the "file" protocol
// currently resolves to this package's in-process transport. go-git's
// stock file transport execs git-upload-pack — the system-git
// dependency this package must never have. Tests assert on this so a
// future go-git upgrade or init-order change can't silently restore
// the shell-out path.
func InstalledFileTransportIsPureGo() bool {
	_, ok := client.Protocols["file"].(*localTransport)
	return ok
}

// ensure the interface stays satisfied as go-git evolves.
var _ transport.Transport = (*localTransport)(nil)
