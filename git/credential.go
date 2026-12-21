package git

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// challengeAuth allows one retry of an anonymous HTTPS request. Keep the
// original transport error if Git or its helper is unavailable. Neither
// helper output stream belongs in an error or a remote URL.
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
	err := repo.Push(opts)
	if a := challengeAuth(err, opts.Auth, dir, opts.RemoteURL); a != nil {
		opts.Auth = a
		err = repo.Push(opts)
	}
	return err
}
