package gh

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSetupGitSurvivesUpgrade(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell stand-ins for gh")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires host Git")
	}
	t.Run("fixture", func(t *testing.T) { checkHelperUpgrade(t, "") })
	if binary := os.Getenv("S457_GH_TEST_BINARY"); binary != "" {
		if !filepath.IsAbs(binary) || filepath.Base(binary) != "gh" {
			t.Fatal("expected an absolute path to the gh fixture")
		}
		t.Run("real-gh", func(t *testing.T) { checkHelperUpgrade(t, binary) })
	}
}

func checkHelperUpgrade(t *testing.T, binary string) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, key := range []string{"GH_PATH", "GH_VERSION", "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "GIT_CONFIG_PARAMETERS", "GIT_TRACE", "GIT_TRACE_CURL", "GIT_CURL_VERBOSE", "GIT_TRACE2", "GIT_TRACE2_EVENT"} {
		t.Setenv(key, "")
	}
	t.Setenv("BASHY_OFFLINE", "1")
	t.Setenv("BASHY_BIN_CACHE", dir)
	t.Setenv("GH_CONFIG_DIR", filepath.Join(dir, "config"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "gitconfig"))
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("NO_PROXY", "127.0.0.1")
	t.Setenv("no_proxy", "127.0.0.1")
	old := filepath.Join(dir, "gh", DefaultVersion, "gh")
	if err := os.MkdirAll(filepath.Dir(old), 0700); err != nil {
		t.Fatal(err)
	}
	// Mirror gh's helper reset and quoting when the optional real CLI
	// fixture is unavailable. No login or external service is needed.
	setup := []byte(`#!/bin/sh
set -e
[ "$1 $2" = "auth setup-git" ]
key=credential.https://github.com.helper
git config --global --replace-all "$key" ""
git config --global --add "$key" "!'$GH_PATH' auth git-credential"
`)
	if binary != "" {
		var err error
		setup, err = os.ReadFile(binary)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(old, setup, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := NewGhCmd()
	cmd.SetArgs([]string{"auth", "setup-git", "--hostname", "github.com", "--force"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "config", "--global", "--get-all", "credential.https://github.com.helper").Output()
	if err != nil || !strings.HasPrefix(string(out), "\n!") || strings.Contains(string(out), DefaultVersion) {
		t.Fatal("expected a reset and version-independent helper")
	}
	helper := strings.TrimSpace(string(out))
	if err := os.RemoveAll(filepath.Dir(old)); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(dir, "gh", "next", "gh")
	if err := os.MkdirAll(filepath.Dir(next), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(next, []byte(`#!/bin/sh
[ "$1 $2 $3" = "auth git-credential get" ] || exit 0
printf 'username=%s\npassword=%s\n' "$FAKE_USER" "$FAKE_PASS"
`), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := managedEnv(next, []string{"version"}); err != nil {
		t.Fatal(err)
	}

	// Replay the configured helper against a loopback-only private remote.
	user, pass := rand.Text(), rand.Text()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != user || p != pass {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/HEAD" {
			w.Write([]byte("ref: refs/heads/main\n"))
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(strings.Repeat("1", 40) + "\trefs/heads/main\n"))
	}))
	defer server.Close()
	ls := exec.Command("git", "-c", "credential.helper="+helper, "ls-remote", server.URL)
	ls.Env = append(os.Environ(), "FAKE_USER="+user, "FAKE_PASS="+pass)
	refs, err := ls.Output()
	if err != nil || !strings.Contains(string(refs), "refs/heads/main") {
		t.Fatal("git ls-remote failed to authenticate with the upgraded helper")
	}
}

func TestHelperRefreshFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell stand-in for gh")
	}
	dir := t.TempDir()
	t.Setenv("BASHY_OFFLINE", "1")
	t.Setenv("BASHY_BIN_CACHE", dir)
	t.Setenv("GH_VERSION", "")
	t.Setenv("GH_PATH", "")
	// A directory cannot be replaced by the new hard link, even as root.
	if err := os.MkdirAll(filepath.Join(dir, "git helpers", "gh"), 0700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "gh", DefaultVersion, "gh")
	if err := os.MkdirAll(filepath.Dir(bin), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
[ -z "$GH_PATH" ] && [ "$GH_NO_UPDATE_NOTIFIER" = 1 ]
`), 0700); err != nil {
		t.Fatal(err)
	}

	for _, args := range []string{"pr list", "auth status", "auth login", "auth setup-git", "--repo owner/repo auth setup-git"} {
		t.Run(args, func(t *testing.T) {
			var stderr strings.Builder
			cmd := NewGhCmd()
			cmd.SetArgs(strings.Fields(args))
			cmd.SetErr(&stderr)
			err := cmd.Execute()
			if args == "pr list" || args == "auth status" {
				if err != nil {
					t.Fatalf("unrelated command failed: %v", err)
				}
				got := stderr.String()
				if strings.Count(got, "\n") != 1 || !strings.Contains(got, "refresh failed") || !strings.Contains(got, "rerun bashy gh auth setup-git") {
					t.Fatalf("expected one actionable warning, got %q", got)
				}
			} else if err == nil || !strings.Contains(err.Error(), "prepare Git credential helper") {
				t.Fatalf("expected a hard helper error, got %v", err)
			}
		})
	}
}
