package probe

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && strings.HasPrefix(os.Args[1], "--remote-debugging-port=") {
		port := strings.TrimPrefix(os.Args[1], "--remote-debugging-port=")
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
		if err != nil {
			os.Exit(2)
		}
		// Bound the fake's lifetime even when testing a broken launcher.
		shutdown := time.AfterFunc(5*time.Second, func() { _ = listener.Close() })
		_ = http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		shutdown.Stop()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestProbeStopsOnCallerExit(t *testing.T) {
	if raw := os.Getenv("YOKE_TEST_PROBE_CALLER"); raw != "" {
		port, err := strconv.Atoi(raw)
		if err != nil {
			t.Fatal(err)
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		m := DefaultSessionManager()
		m.Available = func(context.Context, string) bool {
			if portInUse(port) {
				os.Exit(0)
			}
			return false
		}
		_, err = m.EnsureRunning(context.Background(), SessionConfig{
			URL: "http://127.0.0.1:" + raw, ChromePath: exe, UserDataDir: os.Getenv("YOKE_TEST_PROBE_PROFILE"),
		})
		t.Fatalf("caller did not observe fake launch: %v", err)
	}

	isolateProbeCache(t)
	port := reserveTestProbePort(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProbeStopsOnCallerExit$")
	cmd.Env = append(os.Environ(), "YOKE_TEST_PROBE_CALLER="+strconv.Itoa(port),
		"YOKE_TEST_PROBE_PROFILE="+filepath.Join(t.TempDir(), "profile"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fake caller: %v\n%s", err, out)
	}
	assertProbeStopped(t, port)
}

func TestSharedProbeStopsAfterIdle(t *testing.T) {
	for _, name := range []string{"temporary", "initialized"} {
		t.Run(name, func(t *testing.T) {
			isolateProbeCache(t)
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			port := reserveTestProbePort(t)
			defaultProfile := DefaultUserDataDir(port)
			if name == "initialized" {
				if err := os.MkdirAll(filepath.Join(defaultProfile, "Default"), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			const idle = 500 * time.Millisecond
			m := DefaultSessionManager()
			m.Launch = func(path string, port int, profile string) (*BrowserProcess, error) {
				return startProbeOwner(ownerConfig{Path: path, Port: port, Profile: profile, Idle: idle})
			}
			cfg := SessionConfig{URL: "http://127.0.0.1:" + strconv.Itoa(port), ChromePath: exe}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			first, err := m.EnsureRunning(ctx, cfg)
			if err != nil || !first.Started {
				t.Fatalf("start fake probe: %+v, %v", first, err)
			}
			if holder, ok := lockfile.Owner(ownerPath(port)); !ok || holder.PID <= 0 || holder.PID == os.Getpid() {
				t.Fatalf("expected separate owner, got %+v, %t", holder, ok)
			}
			if (first.UserDataDir == defaultProfile) != (name == "initialized") {
				t.Fatalf("unexpected profile %q for %s", first.UserDataDir, name)
			}

			before, err := os.Stat(ownerPath(port))
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(idle / 2)
			second, err := m.EnsureRunning(ctx, cfg)
			if err != nil || second.Started {
				t.Fatalf("reuse fake probe: %+v, %v", second, err)
			}
			after, err := os.Stat(ownerPath(port))
			if err != nil || !after.ModTime().After(before.ModTime()) {
				t.Fatalf("reuse did not refresh the owner's idle deadline: %v", err)
			}

			assertProbeStopped(t, port)
			deadline := time.Now().Add(time.Second)
			for {
				if _, ok := lockfile.Owner(ownerPath(port)); !ok {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("probe owner still holds its lock")
				}
				time.Sleep(10 * time.Millisecond)
			}
			_, err = os.Stat(first.UserDataDir)
			if name == "temporary" && !os.IsNotExist(err) {
				t.Fatalf("temporary profile still exists: %v", err)
			}
			if name == "initialized" && err != nil {
				t.Fatalf("initialized profile disappeared: %v", err)
			}
		})
	}
}

func TestProbeStopsIfSharedOwnerIsKilled(t *testing.T) {
	isolateProbeCache(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	port := reserveTestProbePort(t)
	cfg := SessionConfig{
		URL: "http://127.0.0.1:" + strconv.Itoa(port), ChromePath: exe,
		UserDataDir: filepath.Join(t.TempDir(), "profile"),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if _, err := DefaultSessionManager().EnsureRunning(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	holder, ok := lockfile.Owner(ownerPath(port))
	if !ok || holder.PID <= 0 || holder.PID == os.Getpid() {
		t.Fatalf("expected separate owner, got %+v, %t", holder, ok)
	}
	owner, err := os.FindProcess(holder.PID)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Release()
	if err := owner.Kill(); err != nil {
		t.Fatalf("kill test owner: %v", err)
	}
	assertProbeStopped(t, port)
}

func isolateProbeCache(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("LocalAppData", dir)
	t.Setenv("TMPDIR", dir)
	t.Setenv("TEMP", dir)
	t.Setenv("TMP", dir)
}

func reserveTestProbePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func assertProbeStopped(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for portInUse(port) {
		if time.Now().After(deadline) {
			t.Fatal("fake browser still running")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
