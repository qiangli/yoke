package feed

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/qiangli/yoke/pkg/feed/gitstore"
)

func gitTestEnv(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("BASHY_HOME", filepath.Join(root, "bashyhome"))
	t.Setenv("GIT_AUTHOR_NAME", "Feed Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "feed@test.local")
	t.Setenv("GIT_COMMITTER_NAME", "Feed Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "feed@test.local")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	return root
}

func runGitTest(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func TestGitSinkPutGetLocalBare(t *testing.T) {
	root := gitTestEnv(t)
	ctx := context.Background()
	remote := filepath.Join(root, "remote.git")
	runGitTest(t, "init", "--bare", remote)

	s, err := OpenSink(SinkConfig{Name: "g1", Kind: "github", Target: remote})
	if err != nil {
		t.Fatalf("OpenSink: %v", err)
	}
	if s.Kind() != "github" || s.Name() != "g1" {
		t.Fatalf("sink = %q/%q", s.Kind(), s.Name())
	}

	data := []byte(`{"headline":"hi"}`)
	url, err := s.Put(ctx, "posts/hello.json", data)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	wantURL := remote + "#main:posts/hello.json"
	if url != wantURL {
		t.Fatalf("Put URL = %q, want %q", url, wantURL)
	}

	// The commit really landed on the remote branch with the right message.
	got := runGitTest(t, "--git-dir="+remote, "show", "main:posts/hello.json")
	if got != string(data) {
		t.Fatalf("remote content = %q, want %q", got, data)
	}
	msg := strings.TrimSpace(runGitTest(t, "--git-dir="+remote, "log", "--format=%s", "-1", "main"))
	if msg != "feed: post posts/hello.json" {
		t.Fatalf("commit message = %q", msg)
	}

	// Get works via relPath and via the URL Put returned.
	for _, ref := range []string{"posts/hello.json", url} {
		back, err := s.Get(ctx, ref)
		if err != nil {
			t.Fatalf("Get(%q): %v", ref, err)
		}
		if !bytes.Equal(back, data) {
			t.Fatalf("Get(%q) = %q, want %q", ref, back, data)
		}
	}

	// Re-putting identical content is a no-op success (no empty commit, push ok).
	if _, err := s.Put(ctx, "posts/hello.json", data); err != nil {
		t.Fatalf("Put identical: %v", err)
	}

	// Updated content commits and pushes.
	data2 := []byte(`{"headline":"hi2"}`)
	if _, err := s.Put(ctx, "posts/hello.json", data2); err != nil {
		t.Fatalf("Put update: %v", err)
	}
	back, err := s.Get(ctx, "posts/hello.json")
	if err != nil || !bytes.Equal(back, data2) {
		t.Fatalf("Get after update = %q,%v", back, err)
	}
}

func TestGitSinkBranchDefault(t *testing.T) {
	gitTestEnv(t)
	s, err := OpenSink(SinkConfig{Name: "g", Kind: "github", Target: "/tmp/x.git", Branch: ""})
	if err != nil {
		t.Fatal(err)
	}
	if gs, ok := s.(*gitSink); !ok || gs.branch != "main" {
		t.Fatalf("default branch not applied: %#v", s)
	}
}

func TestGitSinkGetMissing(t *testing.T) {
	root := gitTestEnv(t)
	remote := filepath.Join(root, "remote.git")
	runGitTest(t, "init", "--bare", remote)
	s, err := OpenSink(SinkConfig{Name: "g", Kind: "github", Target: remote})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), "posts/a.json", []byte("a")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if _, err := s.Get(context.Background(), "posts/nope.json"); err == nil {
		t.Fatal("Get missing: nil error")
	}
}

func TestGitSinkRejectsTraversal(t *testing.T) {
	gitTestEnv(t)
	s, err := OpenSink(SinkConfig{Name: "g", Kind: "github", Target: "/tmp/x.git"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), "../evil", []byte("x")); err == nil {
		t.Fatal("Put ../evil: nil error")
	}
	if _, err := s.Get(context.Background(), "../evil"); err == nil {
		t.Fatal("Get ../evil: nil error")
	}
}

func TestBuildGitURL(t *testing.T) {
	cases := []struct {
		remote string
		branch string
		rel    string
		want   string
	}{
		{"https://github.com/owner/repo.git", "main", "p/a.json",
			"https://raw.githubusercontent.com/owner/repo/main/p/a.json"},
		{"https://github.com/owner/repo", "pages", "p/a.json",
			"https://raw.githubusercontent.com/owner/repo/pages/p/a.json"},
		{"git@github.com:owner/repo.git", "main", "p/a.json",
			"https://raw.githubusercontent.com/owner/repo/main/p/a.json"},
		{"ssh://git@github.com/owner/repo.git", "main", "p/a.json",
			"https://raw.githubusercontent.com/owner/repo/main/p/a.json"},
		{"/tmp/remote.git", "main", "p/a.json",
			"/tmp/remote.git#main:p/a.json"},
		{"git@example.com:feed.git", "main", "p/a.json",
			"git@example.com:feed.git#main:p/a.json"},
	}
	for _, c := range cases {
		if got := buildGitURL(c.remote, c.branch, c.rel); got != c.want {
			t.Errorf("buildGitURL(%q) = %q, want %q", c.remote, got, c.want)
		}
	}
}

func TestGitSinkCacheUnderBashyHome(t *testing.T) {
	root := gitTestEnv(t)
	remote := filepath.Join(root, "remote.git")
	runGitTest(t, "init", "--bare", remote)
	s, err := OpenSink(SinkConfig{Name: "g1", Kind: "github", Target: remote})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), "p/a.json", []byte("a")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	gs := s.(*gitSink)
	wantDir := filepath.Join(root, "bashyhome", "feed", "sinks", "g1")
	if gs.dir != wantDir {
		t.Fatalf("cache dir = %q, want %q", gs.dir, wantDir)
	}
	if _, err := os.Stat(filepath.Join(wantDir, ".git")); err != nil {
		t.Fatalf("cache clone missing: %v", err)
	}
}

func TestGitSinkPublicURL(t *testing.T) {
	root := gitTestEnv(t)
	ctx := context.Background()
	remote := filepath.Join(root, "remote.git")
	runGitTest(t, "init", "--bare", remote)

	s, err := OpenSink(SinkConfig{Name: "g1", Kind: "github", Target: remote, PublicURL: "https://example.test/feed/"})
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"headline":"hi"}`)
	url, err := s.Put(ctx, "posts/hello.json", data)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if want := "https://example.test/feed/posts/hello.json"; url != want {
		t.Fatalf("Put URL = %q, want %q", url, want)
	}
	back, err := s.Get(ctx, url)
	if err != nil || !bytes.Equal(back, data) {
		t.Fatalf("Get(public URL) = %q,%v", back, err)
	}
}

func TestCircleGitStoreUsesVaultForPublishAndIntake(t *testing.T) {
	root := gitTestEnv(t)
	const address = "https://github.com/fixture/shared.git"
	bare := filepath.Join(root, "circle.git")
	runGitTest(t, "init", "--bare", "--initial-branch=discussion", bare)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "gitconfig"))
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+bare+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", address)
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	var memberCalls, ownerCalls atomic.Int32
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/secrets/github-circle-fixture.shared" {
			t.Errorf("unexpected repository secret %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		switch r.Header.Get("Authorization") {
		case "Bearer fixture-member-vault":
			memberCalls.Add(1)
			fmt.Fprint(w, `{"value":"fixture-member-credential"}`)
		case "Bearer fixture-owner-vault":
			ownerCalls.Add(1)
			fmt.Fprint(w, `{"value":"fixture-owner-credential"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer vault.Close()
	t.Setenv("BASHY_CLOUDBOX_URL", vault.URL)
	t.Setenv("BASHY_SECRETS_TOKEN", "fixture-member-vault")
	const path = "rooms/fixture/msg/one.json"
	const body = `{"body":"message fixture"}`
	if err := PutStoreFile(t.Context(), address, path, []byte(body)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_SECRETS_TOKEN", "fixture-owner-vault")
	visits := 0
	err := VisitNewStoreFiles(t.Context(), address, "rooms", 1024, func(gotPath string, data []byte) error {
		visits++
		if gotPath != path || string(data) != body {
			t.Errorf("visited %s = %q", gotPath, data)
		}
		return nil
	})
	if err != nil || visits != 1 || memberCalls.Load() != 3 || ownerCalls.Load() != 2 {
		t.Fatalf("delivery: visits=%d member vault reads=%d owner vault reads=%d err=%v",
			visits, memberCalls.Load(), ownerCalls.Load(), err)
	}
	if _, err := os.Stat(os.Getenv("GIT_CONFIG_GLOBAL")); !os.IsNotExist(err) {
		t.Fatalf("store wrote to the host Git configuration: %v", err)
	}
}

func TestGitStoreFailuresNameRunnableVerifyCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a shell executable")
	}
	root := gitTestEnv(t)
	const remote = "https://github.com/fixture/shared.git"
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"value":"fixture-only-token"}`)
	}))
	defer vault.Close()
	t.Setenv("BASHY_CLOUDBOX_URL", vault.URL)
	t.Setenv("BASHY_SECRETS_TOKEN", "fixture-vault-token")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	fake := filepath.Join(root, "git")
	if err := os.WriteFile(fake, []byte(`#!/bin/sh
case "$1" in
  "$FIXTURE_FAIL_GIT") echo 'fixture remote unavailable' >&2; exit 1 ;;
  symbolic-ref) echo discussion ;;
  rev-parse) exit 1 ;;
  show)
    [ "$FIXTURE_FAIL_GIT" = push ] || exit 1
    cat rooms/fixture/msg/one.json ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	old := gitstore.Bin
	gitstore.Bin = func() string { return fake }
	t.Cleanup(func() { gitstore.Bin = old })

	for _, stage := range []struct{ operation, code string }{
		{"clone", "git-store-write"},
		{"push", "git-store-push"},
	} {
		t.Run(stage.operation, func(t *testing.T) {
			t.Setenv("FIXTURE_FAIL_GIT", stage.operation)
			t.Setenv("HOME", t.TempDir()) // each stage starts with no host delay
			err := PutGitStoreFile(t.Context(), remote, "rooms/fixture/msg/one.json", []byte("fixture message"))
			if err == nil || !strings.Contains(err.Error(), stage.code) ||
				!strings.Contains(err.Error(), "fixture remote unavailable") ||
				!strings.Contains(err.Error(), gitstore.VerifyCommand(remote)) {
				t.Fatalf("store %s error: %v", stage.operation, err)
			}
		})
	}
}
