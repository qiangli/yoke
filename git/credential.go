package git

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// challengeAuth allows one retry of an anonymous HTTPS request. Keep the
// original transport error if Git or its helper is unavailable. Neither
// helper output stream belongs in an error or a remote URL. Asking the
// configured helper is the one thing the native engine leaves to the host git:
// without it a person's stored sign-in would not work.
func challengeAuth(err error, current transport.AuthMethod, dir, remote string) transport.AuthMethod {
	if current != nil || !errors.Is(err, transport.ErrAuthenticationRequired) {
		return nil
	}
	u, err := url.Parse(remote)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil
	}
	// The argv push path can reach the challenge without resolving env auth.
	if auth, _ := BuildAuthMethod(AuthConfig{}); auth != nil {
		return auth
	}
	path := strings.TrimLeft(u.Path, "/")
	if strings.ContainsAny(u.Host+path, "\x00\r\n") {
		return nil // never allow a decoded URL to add protocol fields
	}
	input := "protocol=https\nhost=" + u.Host + "\n"
	if path != "" {
		input += "path=" + path + "\n"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := runHostInput(ctx, dir, []string{"-c", "credential.interactive=false", "credential", "fill"}, strings.NewReader(input+"\n"))
	if err != nil || res.ExitCode != 0 {
		return nil
	}
	var auth githttp.BasicAuth
	for line := range strings.SplitSeq(res.Stdout, "\n") {
		key, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "=")
		if !ok {
			break
		}
		switch key {
		case "username":
			auth.Username = value
		case "password":
			auth.Password = value
		}
	}
	if auth.Username == "" || auth.Password == "" {
		return nil
	}
	return &auth
}

func pushWithHelper(repo *gogit.Repository, dir string, opts *gogit.PushOptions) error {
	// Push resolves RemoteURL to the push endpoint, which can differ from fetch.
	remote, err := repo.Remote(opts.RemoteName)
	if errors.Is(err, gogit.ErrRemoteNotFound) {
		ep, e := transport.NewEndpoint(opts.RemoteName)
		if e != nil || ep.Protocol != "file" {
			return err
		}
		remote = gogit.NewRemote(repo.Storer, &config.RemoteConfig{Name: opts.RemoteName, URLs: []string{opts.RemoteName}})
	} else if err != nil {
		return err
	}
	urls := remote.Config().URLs
	if len(urls) > 0 && opts.RemoteURL == "" {
		raw := urls[len(urls)-1]
		if ep, e := transport.NewEndpoint(raw); e == nil && ep.Protocol == "file" {
			if ep.Host != "" {
				return fmt.Errorf("native push cannot use file URL with host %s", ep.Host)
			}
			if !strings.HasPrefix(raw, "file://") && !filepath.IsAbs(raw) {
				opts.RemoteURL = filepath.Join(dir, raw)
			}
		}
	}
	if st, ok := repo.Storer.(*filesystem.Storage); ok {
		_, base, e := mainGitDir(dir)
		if e == nil {
			st.BeforeTipUpdate = func(ref *plumbing.Reference) error {
				if !ref.Name().IsRemote() {
					return nil
				}
				var old plumbing.Hash
				prior, e := repo.Reference(ref.Name(), false)
				if e == nil {
					old = prior.Hash()
				} else if !errors.Is(e, plumbing.ErrReferenceNotFound) {
					return e
				}
				if old == ref.Hash() {
					return nil
				}
				return appendLogEntry(repo, base, ref.Name(), old, ref.Hash(), "update by push")
			}
			defer func() { st.BeforeTipUpdate = nil }()
		}
	}
	err = remote.Push(opts)
	if a := challengeAuth(err, opts.Auth, dir, opts.RemoteURL); a != nil {
		opts.Auth = a
		err = remote.Push(opts)
	}
	return err
}

// outsideRepositories is a folder in no repository: a clone does not use the
// settings, and so the credential helper, of the repository one stands in.
func outsideRepositories() string {
	return filepath.VolumeName(os.TempDir()) + string(filepath.Separator)
}
