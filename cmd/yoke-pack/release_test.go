//go:build packrelease

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/gomod"
	"github.com/qiangli/yoke/pkg/room"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The release check uses the archived hosts and their matching adapters.
// Only the checksum module is a local fixture. Both hosts read the real store.
func TestPackRelease(t *testing.T) {
	if os.Getenv("PACK_RELEASE") == "" {
		t.Fatal("release fixtures required")
	}
	root, err := filepath.Abs(os.Getenv("PACK_RELEASE"))
	check(t, err)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	first := filepath.Join(root, "first", "bashy"+ext)
	last := filepath.Join(root, "released", "bashy"+ext)
	outpost := filepath.Join(root, "first", "outpost"+ext)
	for _, file := range []string{first, last, outpost} {
		_, err := os.Stat(file)
		check(t, err)
	}
	build, err := os.MkdirTemp(root, ".build-")
	check(t, err)
	defer os.RemoveAll(build)
	binary := filepath.Join(build, "yoke"+ext)
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("pack build: %v %s", err, out)
	}
	program, err := os.ReadFile(binary)
	check(t, err)
	setup := func(t *testing.T) string {
		home, err := os.MkdirTemp(root, ".release-")
		check(t, err)
		t.Cleanup(func() { os.RemoveAll(home) })
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		t.Setenv("BASHY_HOME", filepath.Join(home, ".bashy"))
		t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
		t.Setenv("BASHY_OFFLINE", "1")
		t.Setenv("BASHY_HINTS", "off")
		t.Setenv("PATH", filepath.Dir(first)+string(os.PathListSeparator)+os.Getenv("PATH"))
		card := room.Card{ID: "fixture", Nick: "worker", PID: os.Getppid(), Tool: "codex"}
		check(t, card.RecordDispatch(os.Getpid(), "worker"))
		write := func(path string, data []byte) {
			check(t, os.MkdirAll(filepath.Dir(path), 0700))
			check(t, os.WriteFile(path, data, 0600))
		}
		manifest, err := os.ReadFile("manifest.json")
		check(t, err)
		var m struct{ Version string }
		check(t, json.Unmarshal(manifest, &m))

		hashes := filepath.Join(home, "hashes")
		for name, data := range map[string][]byte{"manifest.json": manifest, "yoke" + ext: program} {
			write(filepath.Join(home, ".bashy", "yoke", "incoming", m.Version, name), data)
			write(filepath.Join(hashes, runtime.GOOS+"-"+runtime.GOARCH, name+".sha256"), []byte(fmt.Sprintf("%x", sha256.Sum256(data))))
		}
		store := fleet.PackStore{Reserved: func(n string) bool { return n != "mb" && n != "inbox" }, Run: func(context.Context, string, []string, ...string) ([]byte, error) {
			return json.Marshal(gomod.Info{Path: fleet.PackHashes, Version: m.Version, Dir: hashes, Sum: "h1:fixture"})
		}}
		check(t, store.InstallFirst("3dbbc4f85cd8608d69913e1aab1af19adf08cfb674ac8801b89c5895e0c6f40a"))
		check(t, store.Update(t.Context(), m.Version))
		return home
	}
	run := func(home, bin string, args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), bin, args...)
		cmd.Dir = home
		wrappers := filepath.Join(root, "wrappers")
		if bin != last && len(args) > 0 && (args[0] == "mb" || args[0] == "shell") {
			wrappers = filepath.Join(home, "no-fallback")
		}
		cmd.Env = append(os.Environ(), "BASHY_ADAPTERS_ROOT="+wrappers, "BASHY_ADAPTER_CACHE="+filepath.Join(filepath.Dir(bin), "cache"))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	t.Run("shared", func(t *testing.T) {
		home := setup(t)
		done := make(chan error, 2)
		for bin, msg := range map[string]string{first: "from-pack", last: "from-release"} {
			go func() {
				out, err := run(home, bin, "mb", "post", msg)
				if err != nil {
					err = fmt.Errorf("%s: %w: %s", msg, err, out)
				}
				done <- err
			}()
		}
		a, b := <-done, <-done
		check(t, a)
		check(t, b)
		read := func(bin string) {
			out, err := run(home, bin, "inbox", "--peek")
			if err != nil || strings.Count(out, "from-pack") != 1 || strings.Count(out, "from-release") != 1 {
				t.Fatalf("shared inbox: %v %s", err, out)
			}
		}
		read(first)
		read(last)
		out, err := run(home, first, "yoke", "update", "--undo")
		if err != nil || !strings.Contains(out, "active v0.1.0 (0 commands)") {
			t.Fatalf("undo: %v %s", err, out)
		}
		read(first)
		read(last)
	})
	t.Run("wire", func(t *testing.T) {
		home := setup(t)
		var seen atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/api/v1/profile" || r.Header.Get("Authorization") != "Bearer fixture" {
				http.NotFound(w, r)
				return
			}
			seen.Store(true)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"p-fixture","cards":{"public":{"display_name":"Fixture"}}}`)
		}))
		defer server.Close()
		dir := filepath.Join(home, ".config", "outpost")
		check(t, os.MkdirAll(dir, 0700))
		check(t, os.WriteFile(filepath.Join(dir, "agent.json"), []byte(fmt.Sprintf(`{"cloudbox":{"host":"fixture","portal_url":%q,"token":"fixture"}}`, server.URL)), 0600))
		out, err := run(home, outpost, "shell", "-c", "bashy mb send reader@p-fixture fixture-mail")
		if !seen.Load() || err == nil || !strings.Contains(out, "[hub-storage-not-configured]") {
			t.Fatalf("profile request=%t, exit=%v, output=%s", seen.Load(), err, out)
		}
		if data, err := os.ReadFile(filepath.Join(home, ".bashy", "mb", "posts.jsonl")); len(data) > 0 || err != nil && !os.IsNotExist(err) {
			t.Fatal("unexpected local board", err)
		}
	})
}
