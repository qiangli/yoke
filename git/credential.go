package git

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	raw "github.com/go-git/go-git/v5/plumbing/format/config"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// challengeAuth allows one retry of an anonymous HTTPS request. Keep the
// original transport error on failure. Never forward either helper stream.
func challengeAuth(ctx context.Context, err error, current transport.AuthMethod, dir, remote string) transport.AuthMethod {
	return challengeAuthIn(ctx, err, current, dir, dir, remote)
}

// Clone consults only system and global config, but a helper specified with
// a relative path still runs from the directory of the command.
func challengeAuthIn(ctx context.Context, err error, current transport.AuthMethod, configDir, dir, remote string) transport.AuthMethod {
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
	if activeHostFallback() != "" {
		return nil // preserve the restriction on starting helper processes
	}
	cfgs, err := configSources(configDir, "")
	if err != nil {
		return nil
	}
	var helpers []string
	var auth githttp.BasicAuth
	var usePath bool
	apply := func(opts raw.Options) {
		for _, o := range opts {
			switch strings.ToLower(o.Key) {
			case "helper":
				if o.Value == "" {
					helpers = nil
				} else {
					helpers = append(helpers, o.Value)
				}
			case "username":
				auth.Username = o.Value
			case "usehttppath":
				usePath = enabledStatusBool(strings.ToLower(o.Value))
			}
		}
	}
	matches := func(name string) bool {
		if name == "" {
			return true
		}
		scope, e := url.Parse(name)
		if e != nil || scope.Scheme != u.Scheme || scope.User != nil || !strings.EqualFold(scope.Host, u.Host) {
			return false
		}
		prefix := strings.Trim(scope.Path, "/")
		return prefix == "" || path == prefix || strings.HasPrefix(path, prefix+"/")
	}
	for _, cfg := range cfgs {
		section := cfg.Raw.Section("credential")
		apply(section.Options)
		for _, sub := range section.Subsections {
			if matches(sub.Name) {
				apply(sub.Options)
			}
		}
	}
	// Exec already appended each -c to the inherited quoted parameters.
	lookup := func(k string) (string, bool) {
		if k == "GIT_CONFIG_PARAMETERS" {
			if params, ok := ctx.Value(hookConfigKey{}).(string); ok {
				return params, true
			}
		}
		return os.LookupEnv(k)
	}
	if err := visitEnvironmentConfig(lookup, func(k, v string) {
		section, scope, name, _ := splitConfigKey(k)
		if section == "credential" && matches(scope) {
			apply(raw.Options{&raw.Option{Key: name, Value: v}})
		}
	}); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, helper := range helpers {
		input := "protocol=https\nhost=" + u.Host + "\n"
		if usePath && path != "" {
			input += "path=" + path + "\n"
		}
		if auth.Username != "" {
			input += "username=" + auth.Username + "\n"
		}
		if auth.Password != "" {
			input += "password=" + auth.Password + "\n"
		}
		if strings.ContainsAny(auth.Username+auth.Password, "\x00\r\n") {
			return nil
		}
		answer, ok := credentialGet(ctx, dir, helper, input+"\n")
		if !ok {
			continue
		}
		for line := range strings.SplitSeq(answer, "\n") {
			key, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "=")
			if !ok {
				break
			}
			if strings.ContainsAny(value, "\x00\r") {
				return nil
			}
			switch key {
			case "username":
				auth.Username = value
			case "password":
				auth.Password = value
			case "quit":
				if enabledStatusBool(strings.ToLower(value)) {
					return nil
				}
			}
		}
		if auth.Username != "" && auth.Password != "" {
			return &auth
		}
	}
	return nil
}

// Only configured commands enter the shell. URL fields and partial answers
// travel through stdin, never through command arguments.
func credentialGet(ctx context.Context, dir, helper, input string) (string, bool) {
	script := strings.HasPrefix(helper, "!")
	if script {
		helper = helper[1:]
	} else if name, _, _ := strings.Cut(helper, " "); !filepath.IsAbs(name) && !strings.Contains(filepath.ToSlash(name), "/") {
		helper = "git-credential-" + helper
	}
	var cmd *exec.Cmd
	if script || strings.ContainsAny(helper, " \t'\"") {
		sh := "sh"
		if runtime.GOOS == "windows" {
			var err error
			sh, err = windowsHookShell()
			if err != nil {
				return "", false
			}
		}
		cmd = exec.CommandContext(ctx, sh, "-c", helper+" get")
	} else {
		cmd = exec.CommandContext(ctx, helper, "get")
	}
	cmd.Dir = dir
	cmd.Env = withEnv(os.Environ(), "GIT_TERMINAL_PROMPT", "0")
	cmd.Env = withEnv(cmd.Env, "GIT_ASKPASS", "")
	cmd.Env = withEnv(cmd.Env, "SSH_ASKPASS", "")
	cmd.Stdin = strings.NewReader(input)
	cmd.WaitDelay = 2 * time.Second
	answer, err := cmd.Output()
	return string(answer), err == nil || errors.Is(err, exec.ErrWaitDelay)
}

func pushWithHelper(ctx context.Context, repo *gogit.Repository, dir string, opts *gogit.PushOptions) error {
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
	destination := opts.RemoteURL
	if destination == "" && len(urls) > 0 {
		destination = urls[len(urls)-1]
	}
	if destination != "" {
		if err := checkLocalSource(ctx, destination); err != nil {
			return err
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
	if a := challengeAuth(ctx, err, opts.Auth, dir, opts.RemoteURL); a != nil {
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
