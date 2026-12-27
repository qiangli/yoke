package git

import (
	"errors"
	"net/url"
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
	err := repo.Push(opts)
	if a := challengeAuth(err, opts.Auth, dir, opts.RemoteURL); a != nil {
		opts.Auth = a
		err = repo.Push(opts)
	}
	return err
}
