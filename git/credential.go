package git

import (
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/config"
	"net/url"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/transport"
)

// challengeAuth allows one retry of an anonymous HTTPS request. Only native authentication
// is eligible. Host credential discovery belongs to explicit external Git.
func challengeAuth(err error, current transport.AuthMethod, _, remote string) transport.AuthMethod {
	if current != nil || !errors.Is(err, transport.ErrAuthenticationRequired) {
		return nil
	}
	u, err := url.Parse(remote)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil
	}
	if strings.ContainsAny(u.Host+u.Path, "\x00\r\n") {
		return nil
	}
	auth, _ := BuildAuthMethod(AuthConfig{})
	return auth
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
	err = remote.Push(opts)
	if a := challengeAuth(err, opts.Auth, dir, opts.RemoteURL); a != nil {
		opts.Auth = a
		err = remote.Push(opts)
	}
	return err
}
