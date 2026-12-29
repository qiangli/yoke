package git

import (
	"context"
	"errors"
	"fmt"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"runtime"

	"strings"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	"github.com/go-git/go-git/v5/plumbing/transport/server"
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
	loader := dotGitLoader{}
	client.InstallProtocol("file", &localTransport{
		inner:  server.NewClient(loader),
		loader: loader,
	})
}

// dotGitLoader resolves a transport endpoint path to a repository
// storer. Unlike server.DefaultLoader it serves non-bare repositories
// too: when the path has a .git subdirectory it chroots into it, so a
// normal worktree clone can be used as a remote.
type dotGitLoader struct{}

func (dotGitLoader) Load(ep *transport.Endpoint) (storer.Storer, error) {
	repo, err := openLinkedAt(ep.Path, false)
	if err != nil {
		return nil, transport.ErrRepositoryNotFound
	}
	return repo.Storer, nil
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
	ep = localTransportEndpoint(ep)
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

var receivePackHooks = []string{"pre-receive", "update", "post-receive", "post-update", "reference-transaction", "proc-receive"}

func (t *localTransport) NewReceivePackSession(ep *transport.Endpoint, auth transport.AuthMethod) (transport.ReceivePackSession, error) {
	ep = localTransportEndpoint(ep)
	if _, err := checkCommandConfig(context.Background(), ep.Path, "receive-pack", receivePackHooks, false, ""); err != nil {
		return nil, fmt.Errorf("%w: %w", err, ErrUnsupported)
	}
	repo, err := openLinkedAt(ep.Path, false)
	if err != nil {
		return nil, err
	}
	cfg, err := repo.Config()
	if err != nil {
		return nil, err
	}
	deny, _, err := ConfigGet(ep.Path, "receive.denyCurrentBranch")
	if err != nil {
		return nil, err
	}
	store, ok := repo.Storer.(*filesystem.Storage)
	if !ok {
		return nil, ErrUnsupported
	}
	for _, key := range []string{"receive.denyNonFastForwards", "receive.denyDeletes", "core.logAllRefUpdates"} {
		section, name, _ := strings.Cut(key, ".")
		if cfg.Raw.Section(section).HasOption(name) {
			continue
		}
		value, found, e := ConfigGet(ep.Path, key)
		if e != nil {
			return nil, e
		}
		if found {
			cfg.Raw.SetOption(section, "", name, value)
		}
	}
	store.ReadExpandedConfig = func() (*config.Config, error) { return cfg, nil }
	base := store.Filesystem().Root()
	store.BeforeTipUpdate = func(ref *plumbing.Reference) error {
		prior, err := repo.Reference(ref.Name(), false)
		var old plumbing.Hash
		if err == nil {
			old = prior.Hash()
		} else if !errors.Is(err, plumbing.ErrReferenceNotFound) {
			return err
		}
		if old == ref.Hash() {
			return nil
		}
		if err := appendLogEntry(repo, base, ref.Name(), old, ref.Hash(), "push"); err != nil {
			return err
		}
		if head, err := repo.Reference(plumbing.HEAD, false); err == nil && head.Target() == ref.Name() {
			return appendLogEntry(repo, base, plumbing.HEAD, old, ref.Hash(), "push")
		}
		return nil
	}
	receiver := server.NewClient(server.MapLoader{ep.String(): store})
	session, err := receiver.NewReceivePackSession(ep, auth)
	if err != nil {
		return session, err
	}
	return &worktreeReceiveSession{session, repo, ep.Path, !cfg.Core.IsBare && !strings.EqualFold(deny, "ignore")}, nil
}

func localTransportEndpoint(ep *transport.Endpoint) *transport.Endpoint {
	if runtime.GOOS == "windows" && ep.Host == "" {
		if path, ok := localURLPath(ep.Path, true); ok {
			copy := *ep
			copy.Path = path
			return &copy
		}
	}
	return ep
}

type worktreeReceiveSession struct {
	transport.ReceivePackSession
	repo          *gogit.Repository
	path          string
	protectBranch bool
}

func (s *worktreeReceiveSession) ReceivePack(ctx context.Context, req *packp.ReferenceUpdateRequest) (*packp.ReportStatus, error) {
	if _, err := checkCommandConfig(ctx, s.path, "receive-pack", receivePackHooks, false, ""); err != nil {
		return nil, fmt.Errorf("%w: %w", err, ErrUnsupported)
	}
	if !s.protectBranch {
		return s.ReceivePackSession.ReceivePack(ctx, req)
	}
	head, err := s.repo.Reference(plumbing.HEAD, false)
	if err != nil {
		return nil, err
	}
	wt, _ := s.repo.Worktree()
	for _, cmd := range req.Commands {
		_, other := branchUsedByOtherWorktree(wt, cmd.Name)
		if cmd.Name == head.Target() || other {
			return nil, fmt.Errorf("[remote rejected] refusing to update checked out branch: %s", cmd.Name)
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
