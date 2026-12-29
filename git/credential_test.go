package git

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// Challenge the first session, then serve the repository entirely in memory
// and on local disk. No request goes to the network.
type privateRemote struct {
	source     *transport.Endpoint
	want       githttp.BasicAuth
	challenges int
}

func (p *privateRemote) authorize(auth transport.AuthMethod) error {
	if auth == nil {
		p.challenges++
		return transport.ErrAuthenticationRequired
	}
	if a, ok := auth.(*githttp.BasicAuth); !ok || *a != p.want {
		return transport.ErrAuthorizationFailed
	}
	return nil
}

func (p *privateRemote) NewUploadPackSession(_ *transport.Endpoint, auth transport.AuthMethod) (transport.UploadPackSession, error) {
	if err := p.authorize(auth); err != nil {
		return nil, err
	}
	return client.Protocols["file"].NewUploadPackSession(p.source, nil)
}

func (p *privateRemote) NewReceivePackSession(_ *transport.Endpoint, auth transport.AuthMethod) (transport.ReceivePackSession, error) {
	if err := p.authorize(auth); err != nil {
		return nil, err
	}
	return client.Protocols["file"].NewReceivePackSession(p.source, nil)
}

func TestHTTPSCredentialHelper(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	t.Chdir(dir)
	for _, key := range []string{"GITHUB_TOKEN", "GIT_TOKEN", HostFallbackEnv, "GIT_CONFIG_PARAMETERS", "GIT_TRACE", "GIT_TRACE2", "GIT_TRACE2_EVENT"} {
		t.Setenv(key, "")
	}
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "config"))
	t.Setenv("FAKE_HELPER", filepath.Join(dir, "helper"))
	write(t, dir, "config", `[credential "https://example.invalid:8443"]
	useHttpPath = true
	helper = "!sh \"$FAKE_HELPER\""
`)
	// Generated values only travel over the helper's private pipe.
	write(t, dir, "helper", `[ "$1" = get ] || exit 1
while IFS= read -r field && [ -n "$field" ]; do
	case "$field" in
		protocol=https) proto=yes ;;
		host=example.invalid:8443) host=yes ;;
		path=team/private.git) path=yes ;;
	esac
done
[ "$proto:$host:$path" = yes:yes:yes ] || exit 1
printf 'username=%s\npassword=%s\n' "$FAKE_USER" "$FAKE_PASS"
`)
	p := &privateRemote{
		source: &transport.Endpoint{Protocol: "file", Path: setupTestRepo(t)},
		want:   githttp.BasicAuth{Username: rand.Text(), Password: rand.Text() + "="},
	}
	t.Setenv("FAKE_USER", p.want.Username)
	t.Setenv("FAKE_PASS", p.want.Password)
	defer client.InstallProtocol("https", client.Protocols["https"])
	client.InstallProtocol("https", p)

	const remote = "https://example.invalid:8443/team/private.git"
	dst := filepath.Join(dir, "clone")
	if _, err := Clone(CloneOptions{URL: remote, Path: dst}); err != nil {
		t.Fatal("private clone failed")
	}
	if _, err := os.Stat(filepath.Join(dst, "hello.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := Fetch(FetchOptions{RepoPath: dst}); err != nil {
		t.Fatal("private fetch failed")
	}
	if _, err := Push(PushOptions{RepoPath: dst}); err != nil {
		t.Fatal("private push failed")
	}
	if res, err := Exec(t.Context(), dst, []string{"push"}); err != nil || res == nil || res.ExitCode != 0 {
		t.Fatal("argv push failed")
	}
	if p.challenges != 4 {
		t.Fatalf("got %d anonymous challenges, want one per operation", p.challenges)
	}
	write(t, p.source.Path, "hello.txt", "upstream change\n")
	hostGit(t, p.source.Path, "commit", "-qm", "advance upstream", "--", "hello.txt")
	want := hostGit(t, p.source.Path, "rev-parse", "HEAD")
	if _, err := Pull(PullOptions{RepoPath: dst}); err != nil {
		t.Fatal("private pull failed")
	}
	if hostGit(t, dst, "rev-parse", "HEAD") != want || hostGit(t, dst, "diff", "HEAD", "--", "hello.txt") != "" {
		t.Fatal("pull did not fast-forward HEAD and the worktree to the upstream commit")
	}
	if p.challenges != 5 {
		t.Fatalf("got %d anonymous challenges, want one more for pull", p.challenges)
	}
	challenge := transport.ErrAuthenticationRequired
	for _, raw := range []string{"http://example.invalid", "https://example.invalid:8443/team/private.git%0A", "https://user@example.invalid"} {
		if challengeAuth(t.Context(), challenge, nil, dir, raw) != nil {
			t.Fatal("unexpected credential for ineligible URL")
		}
	}
	if challengeAuth(t.Context(), errors.New("offline"), nil, dir, remote) != nil || challengeAuth(t.Context(), challenge, &p.want, dir, remote) != nil {
		t.Fatal("unexpected retry")
	}
}

func TestLsRemoteHTTPSNativeAuth(t *testing.T) {
	dir := safetyRepo(t)
	token := rand.Text()
	t.Setenv("GITHUB_TOKEN", token)
	remote := &privateRemote{source: &transport.Endpoint{Protocol: "file", Path: dir}, want: githttp.BasicAuth{Username: "oauth2", Password: token}}
	defer client.InstallProtocol("https", client.Protocols["https"])
	client.InstallProtocol("https", remote)
	got := safetyExec(t, dir, "ls-remote", "-q", "--heads", "https://example.invalid/repository")
	want := mustRealGit(t, dir, "ls-remote", "--heads", dir)
	if got.ExitCode != 0 || got.Stdout != want || remote.challenges != 1 {
		t.Fatalf("list: %+v, challenges %d, want %q", got, remote.challenges, want)
	}
}

func TestLsRemoteSSHAdvertisement(t *testing.T) {
	dir := safetyRepo(t)
	t.Setenv("GIT_SSH_COMMAND", "")
	t.Setenv("GIT_SSH", "")
	// Substitute only the transport session. The SSH URL still passes through
	// native dispatch, pattern selection, and symbolic reference formatting.
	defer client.InstallProtocol("ssh", client.Protocols["ssh"])
	client.InstallProtocol("ssh", client.Protocols["file"])
	got := safetyExec(t, dir, "ls-remote", "--symref", "git@example.invalid:"+filepath.ToSlash(dir), "HEAD")
	want := mustRealGit(t, dir, "ls-remote", "--symref", dir, "HEAD")
	if got.ExitCode != 0 || got.Stdout != want {
		t.Fatalf("list: %+v, want %q", got, want)
	}
}

// A helper that leaves a process behind neither blocks nor loses its answer.
func TestHelperThatLeavesAProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell helper")
	}
	dir := t.TempDir()
	write(t, dir, "config", "[credential]\n\thelper = \"!sleep 30 >/dev/null & printf 'username=u\\\\npassword=p\\\\n'\"\n")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "config"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	start := time.Now()
	auth, _ := challengeAuth(t.Context(), transport.ErrAuthenticationRequired, nil, dir, "https://example.invalid/p").(*githttp.BasicAuth)
	if auth == nil || auth.Username != "u" || auth.Password != "p" || time.Since(start) > 15*time.Second {
		t.Errorf("answered %v after %v", auth != nil, time.Since(start))
	}
}

func TestFailedCommandHidesSignIn(t *testing.T) {
	_, err := RunCheckedExternal(t.Context(), safetyRepo(t), []string{"push", "https://x-access-token:s3cret@127.0.0.1:1/o/r.git", "HEAD:refs/heads/x"})
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("error %v", err)
	}
}

func TestCredentialHelperWithoutGit(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "config"))
	t.Setenv("GIT_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv(HostFallbackEnv, "")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if runtime.GOOS == "windows" {
		write(t, dir, "git.cmd", "@echo off\r\necho invoked > called\r\nexit /b 42\r\n")
		write(t, dir, "git-credential-fixture.cmd", "@echo off\r\nif not \"%1\"==\"get\" exit /b 1\r\necho username=u\r\necho password=p\r\n")
	} else {
		write(t, dir, "git", "#!/bin/sh\necho invoked > called\nexit 42\n")
		write(t, dir, "git-credential-fixture", "#!/bin/sh\n[ \"$1\" = get ] || exit 1\nprintf 'username=u\\npassword=p\\n'\n")
		for _, name := range []string{"git", "git-credential-fixture"} {
			if err := os.Chmod(filepath.Join(dir, name), 0755); err != nil {
				t.Fatal(err)
			}
		}
	}
	if runtime.GOOS != "windows" {
		if _, ok := credentialGet(t.Context(), dir, "./git-credential-fixture", "\n"); !ok {
			t.Error("relative path failed")
		}
	}
	write(t, dir, "config", "[credential]\n helper = fixture\n")
	auth, _ := challengeAuth(t.Context(), transport.ErrAuthenticationRequired, nil, dir, "https://example.invalid/project").(*githttp.BasicAuth)
	if _, err := os.Stat(filepath.Join(dir, "called")); !os.IsNotExist(err) {
		t.Error("started git")
	}
	if auth == nil || auth.Username != "u" || auth.Password != "p" {
		t.Error("missing helper answer")
	}
	t.Setenv(HostFallbackEnv, "refused in a run with limits")
	if challengeAuth(t.Context(), transport.ErrAuthenticationRequired, nil, dir, "https://example.invalid/project") != nil {
		t.Fatal("helper answered during restricted run")
	}
}

func TestCredentialCommandOrder(t *testing.T) {
	dir := setupTestRepo(t)
	for _, k := range []string{"GIT_TOKEN", "GITHUB_TOKEN", HostFallbackEnv} {
		t.Setenv(k, "")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "config"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	write(t, dir, "config", "[credential]\n helper = !echo quit=true #\n")
	p := &privateRemote{source: &transport.Endpoint{Protocol: "file", Path: dir}, want: githttp.BasicAuth{Username: "u", Password: "p"}}
	defer client.InstallProtocol("https", client.Protocols["https"])
	client.InstallProtocol("https", p)
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "credential.helper")
	t.Setenv("GIT_CONFIG_VALUE_0", "")
	t.Setenv("GIT_CONFIG_KEY_1", "credential.helper")
	t.Setenv("GIT_CONFIG_VALUE_1", "!echo username=u #")
	t.Setenv("GIT_CONFIG_PARAMETERS", "'credential.helper'='!echo password=p #' 'credential.helper=unused'")
	const url = "https://example.invalid/project"
	check := func(args ...string) {
		t.Helper()
		res, err := Exec(t.Context(), dir, args)
		if err != nil || res.ExitCode != 0 || !strings.Contains(res.Stdout, "HEAD") {
			t.Error("ordered helper chain failed")
		}
	}
	check("ls-remote", url)
	p.want.Password = "command"
	check("-c", "credential.helper=", "-c", "credential.helper=!echo username=u #", "-ccredential.helper=!echo password=command #", "ls-remote", url)
	// Clone uses the caller's directory to locate its helper, but does not
	// inherit the local repository configuration from that directory.
	write(t, dir, "answer", "username=u\npassword=command\n")
	write(t, dir, "helper", "#!/bin/sh\ncat answer\n")
	if err := os.Chmod(filepath.Join(dir, "helper"), 0755); err != nil {
		t.Fatal(err)
	}
	helper := "./helper"
	if runtime.GOOS == "windows" {
		helper = "!sh ./helper"
	}
	res, err := Exec(t.Context(), dir, []string{"-c", "credential.helper=", "-c", "credential.helper=" + helper, "clone", url, "copy"})
	if err != nil || res.ExitCode != 0 {
		t.Error("clone with relative helper failed")
	}
}
