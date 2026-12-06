package gitstore

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// A host with no git gets the cause and the fix, not a bare PATH error.
func TestMissingGitNamesTheFix(t *testing.T) {
	old := Bin
	Bin = func() string { return "git-that-is-not-installed" }
	t.Cleanup(func() { Bin = old })
	_, err := gitBin()
	if err == nil || !strings.HasPrefix(err.Error(), "git-store-no-git:") || !strings.Contains(err.Error(), "then retry") {
		t.Fatalf("missing git: %v", err)
	}
}

// The store runs the git Bin names, not whatever "git" is on PATH.
func TestStoreRunsTheProvisionedGit(t *testing.T) {
	bin, err := gitBin()
	if err != nil {
		t.Fatal(err)
	}
	if want := Bin(); bin != want && !strings.HasSuffix(bin, want) {
		t.Fatalf("store git = %q, provisioned git = %q", bin, want)
	}
}

// A stored message path is longer than Windows allows by default.
func TestWindowsStoreCommandsAllowLongPaths(t *testing.T) {
	args := []string{"add", "--", "rooms/room/msg/id.json"}
	if got := platformArgs("windows", args); !slices.Equal(got, append([]string{"-c", "core.longpaths=true"}, args...)) {
		t.Fatalf("windows args = %q", got)
	}
	if got := platformArgs("linux", args); !slices.Equal(got, args) {
		t.Fatalf("linux args = %q", got)
	}
}

func TestGitHubProbeUsesOnlyTheRepositoryCredential(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a shell executable")
	}
	const address = "https://github.com/fixture/shared.git"
	const name = "github-circle-fixture.shared"
	const credential = "fixture-only-token"
	var provisioned atomic.Bool
	vault := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/secrets/"+name || r.Header.Get("Authorization") != "Bearer fixture-vault-token" {
			t.Errorf("unexpected vault request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if !provisioned.Load() {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"value":%q}`, credential)
	}))
	defer vault.Close()
	t.Setenv("BASHY_CLOUDBOX_URL", vault.URL)
	t.Setenv("BASHY_SECRETS_TOKEN", "fixture-vault-token")
	t.Setenv("GH_TOKEN", "fixture-unrelated-token")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "credential.helper")
	t.Setenv("GIT_CONFIG_VALUE_0", "fixture-host-helper")
	t.Setenv("WANT_AUTH", "Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+credential)))
	fake := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(fake, []byte(`#!/bin/sh
operation=$1
for arg do
  last=$arg
  case "$arg" in
    clone|fetch|push)
      found_header=0
      found_reset=0
      index=0
      while [ "$index" -lt "$GIT_CONFIG_COUNT" ]; do
        eval 'key=$GIT_CONFIG_KEY_'$index
        eval 'value=$GIT_CONFIG_VALUE_'$index
        case "$key" in
          http.https://github.com/fixture/shared.git.extraHeader)
            [ "$value" = "$WANT_AUTH" ] && found_header=1 ;;
          credential.https://github.com/fixture/shared.git.helper)
            [ -z "$value" ] && found_reset=1 ;;
        esac
        index=$((index+1))
      done
      [ "$found_header$found_reset" = 11 ] || { echo missing-scoped-credential; exit 1; } ;;
    symbolic-ref) echo discussion ;;
    rev-parse) echo fixture-commit ;;
  esac
done
if [ "$operation" = clone ]; then mkdir -p "$last"; fi
`), 0o700); err != nil {
		t.Fatal(err)
	}
	old := Bin
	Bin = func() string { return fake }
	t.Cleanup(func() { Bin = old })
	if _, _, err := Probe(t.Context(), address, true, ""); err == nil ||
		!strings.Contains(err.Error(), "bashy secret set "+name) {
		t.Errorf("missing repository credential error = %v", err)
	}
	provisioned.Store(true)
	if branch, _, err := Probe(t.Context(), address, true, ""); err != nil || branch != "discussion" {
		t.Fatalf("authenticated probe = %q, %v", branch, err)
	}
	if os.Getenv("GIT_CONFIG_COUNT") != "1" || os.Getenv("GIT_CONFIG_VALUE_0") != "fixture-host-helper" {
		t.Fatal("store changed the parent Git environment")
	}
}
