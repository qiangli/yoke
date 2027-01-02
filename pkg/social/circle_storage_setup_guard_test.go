//go:build !windows

package social_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/feed/gitstore"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/principal"
)

const setupStore = "https://git.example.invalid/o/r.git"

// setupGuard is a made-up profile service and a git that only logs its network
// commands, then fails, hangs or works on a local bare repository.
type setupGuard struct {
	t                                 *testing.T
	root, log, mode, pids, url, token string
}

func newSetupGuard(t *testing.T) *setupGuard {
	t.Helper()
	g := &setupGuard{t: t}
	// With no agent variable set the caller is a person, also when the tests
	// themselves run under an agent.
	detect := principal.DetectAgentTool
	principal.DetectAgentTool = func() (string, bool) { return "", false }
	t.Cleanup(func() { principal.DetectAgentTool = detect })
	f := cloudboxfake.New(t)
	g.url, g.token = f.URL(), f.AddOwner("owner@example.com")
	mustProfile(t, g.url, g.token, "visibility", "members")
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	g.root = t.TempDir()
	g.log, g.mode, g.pids = filepath.Join(g.root, "net.log"), filepath.Join(g.root, "mode"), filepath.Join(g.root, "helpers.pid")
	bare := filepath.Join(g.root, "store.git")
	if out, err := exec.Command(real, "init", "--bare", "--initial-branch=discussion", bare).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	t.Setenv("HOME", g.root)
	t.Setenv("BASHY_HOME", filepath.Join(g.root, "bh"))
	for _, key := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_PRINCIPAL", "BASHY_INSTANCE"} {
		t.Setenv(key, "")
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(g.root, "gitconfig"))
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+bare+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", setupStore)
	fake := filepath.Join(g.root, "fakegit")
	script := `#!/bin/sh
case " $* " in
*" clone "*|*" fetch "*|*" push "*)
	echo x >>'` + g.log + `'
	case "$(cat '` + g.mode + `' 2>/dev/null)" in
	hang) sleep 60 & echo $! >>'` + g.pids + `'; wait ;;
	fail) echo 'fatal: Authentication failed' >&2; exit 128 ;;
	esac ;;
esac
exec '` + real + `' "$@"
`
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	prev := gitstore.Bin
	gitstore.Bin = func() string { return fake }
	t.Cleanup(func() {
		gitstore.Bin = prev
		b, _ := os.ReadFile(g.pids)
		for _, s := range strings.Fields(string(b)) {
			if pid, err := strconv.Atoi(s); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	return g
}

func (g *setupGuard) gitMode(m string) {
	if err := os.WriteFile(g.mode, []byte(m), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

// tries counts the network commands git was asked to run.
func (g *setupGuard) tries() int {
	b, _ := os.ReadFile(g.log)
	return strings.Count(string(b), "x")
}

func (g *setupGuard) stateFile() string {
	return filepath.Join(g.root, ".bashy", "git-sync", fmt.Sprintf("%x.json", sha256.Sum256([]byte("git.example.invalid"))))
}

// failures reads the recorded tries of the host: 0 is no delay.
func (g *setupGuard) failures() int {
	var st struct{ Failures int }
	b, err := os.ReadFile(g.stateFile())
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil || json.Unmarshal(b, &st) != nil {
		g.t.Fatalf("delay state: %v %s", err, b)
	}
	return st.Failures
}

func (g *setupGuard) delayed(failures int, next time.Time) {
	if err := os.MkdirAll(filepath.Dir(g.stateFile()), 0o700); err != nil {
		g.t.Fatal(err)
	}
	b := fmt.Sprintf(`{"failures":%d,"next":%q,"store":"%x"}`, failures, next.Format(time.RFC3339), sha256.Sum256([]byte(setupStore)))
	if err := os.WriteFile(g.stateFile(), []byte(b), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

var setupCommands = map[string]func(g *setupGuard) (string, error){
	"profile storage set": func(g *setupGuard) (string, error) {
		return runProfile(g.t, g.url, g.token, "storage", "set", "family", "--address", setupStore)
	},
	"member store set": func(g *setupGuard) (string, error) {
		return runMemberStore(g.t, g.url, g.token, "set", "family", "--address", setupStore)
	},
}

func (g *setupGuard) saved() bool {
	out, err := runProfile(g.t, g.url, g.token, "--json", "show")
	if err != nil {
		g.t.Fatal(err, out)
	}
	return strings.Contains(out, "git.example.invalid")
}

func TestStorageSetupStartsNoGitWhileTheLockIsHeld(t *testing.T) {
	for name, set := range setupCommands {
		t.Run(name, func(t *testing.T) {
			g := newSetupGuard(t)
			dir := filepath.Dir(g.stateFile())
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			lock, err := lockfile.TryAcquire(filepath.Join(dir, "fetch.lock"), lockfile.Holder{Intent: "test"})
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Release()
			out, err := set(g)
			if err == nil || !strings.Contains(err.Error(), "another store fetch is running") {
				t.Fatalf("err = %v %s", err, out)
			}
			if g.tries() != 0 || g.failures() != 0 || g.saved() {
				t.Fatalf("tries=%d failures=%d saved=%t", g.tries(), g.failures(), g.saved())
			}
		})
	}
}

// Setup is not the deliberate retry check: after a failure nobody repeats it
// before the delay ends, agent or person.
func TestStorageSetupDoesNotPassTheDelay(t *testing.T) {
	for name, set := range setupCommands {
		for _, who := range []struct{ name, key, value string }{
			{"agent", "BASHY_AGENT", "robot"},
			{"instance only", "BASHY_INSTANCE", "0190c3f0-1111-7222-8333-444455556666"},
			{"person", "", ""},
		} {
			t.Run(name+"/"+who.name, func(t *testing.T) {
				g := newSetupGuard(t)
				if who.key != "" {
					t.Setenv(who.key, who.value)
				}
				g.gitMode("fail")
				if out, err := set(g); err == nil {
					t.Fatalf("failed setup succeeded: %s", out)
				}
				if g.tries() != 1 || g.failures() != 1 {
					t.Fatalf("first: tries=%d failures=%d", g.tries(), g.failures())
				}
				g.gitMode("")
				for range 3 {
					out, err := set(g)
					if err == nil || !strings.Contains(err.Error(), "only a person can try sooner, with "+gitstore.VerifyCommand(setupStore)) {
						t.Fatalf("err = %v %s", err, out)
					}
				}
				if g.tries() != 1 || g.failures() != 1 || g.saved() {
					t.Fatalf("held: tries=%d failures=%d saved=%t", g.tries(), g.failures(), g.saved())
				}
			})
		}
	}
}

func TestStorageSetupAfterTheDelayRecordsAndResets(t *testing.T) {
	for name, set := range setupCommands {
		t.Run(name, func(t *testing.T) {
			g := newSetupGuard(t)
			g.delayed(3, time.Now().Add(-time.Minute))
			g.gitMode("fail")
			if out, err := set(g); err == nil {
				t.Fatalf("failed setup succeeded: %s", out)
			}
			if g.failures() != 4 || g.saved() {
				t.Fatalf("failures=%d saved=%t", g.failures(), g.saved())
			}
			g.delayed(3, time.Now().Add(-time.Minute))
			g.gitMode("")
			// The member command also needs a hub link, which the fake service
			// does not have: only its git check is under test here.
			out, err := set(g)
			if g.failures() != 0 {
				t.Fatalf("failures=%d after a check that worked: %v %s", g.failures(), err, out)
			}
			if name == "profile storage set" && (err != nil || !g.saved()) {
				t.Fatalf("setup: %v %s", err, out)
			}
		})
	}
}

// The verify commands are the deliberate check: a person passes the delay, an
// agent does not.
func TestStorageVerifyAfterAFailedSetup(t *testing.T) {
	g := newSetupGuard(t)
	if out, err := setupCommands["profile storage set"](g); err != nil {
		t.Fatal(err, out)
	}
	checks := map[string]func() (string, error){
		"profile": func() (string, error) {
			return runProfile(t, g.url, g.token, "storage", "verify", "family")
		},
		"member": func() (string, error) { return runMemberStore(t, g.url, g.token, "verify", "family") },
	}
	for name, check := range checks {
		g.delayed(1, time.Now().Add(time.Hour))
		before := g.tries()
		t.Setenv("BASHY_INSTANCE", "0190c3f0-1111-7222-8333-444455556666")
		if out, err := check(); err == nil || !strings.Contains(err.Error(), "only a person can try sooner") || g.tries() != before {
			t.Fatalf("%s agent: tries %d->%d: %v %s", name, before, g.tries(), err, out)
		}
		t.Setenv("BASHY_INSTANCE", "")
		out, cerr := check()
		if g.tries() == before || g.failures() != 0 {
			t.Fatalf("%s person: tries %d->%d failures=%d %v %s", name, before, g.tries(), g.failures(), cerr, out)
		}
	}
}

// A setup killed while git runs has already counted its try.
func TestInterruptedStorageSetupCounts(t *testing.T) {
	if url := os.Getenv("BASHY_TEST_SETUP_URL"); url != "" {
		t.Setenv("HOME", os.Getenv("BASHY_TEST_SETUP_HOME")) // TestMain moved it
		gitstore.Bin = func() string { return os.Getenv("BASHY_TEST_SETUP_GIT") }
		_, _ = runProfile(t, url, os.Getenv("BASHY_TEST_SETUP_TOKEN"), "storage", "set", "family", "--address", setupStore)
		return
	}
	g := newSetupGuard(t)
	g.gitMode("hang")
	child := exec.Command(os.Args[0], "-test.run=^TestInterruptedStorageSetupCounts$")
	child.Env = append(os.Environ(), "BASHY_TEST_SETUP_URL="+g.url, "BASHY_TEST_SETUP_TOKEN="+g.token, "BASHY_TEST_SETUP_GIT="+gitstore.Bin(), "BASHY_TEST_SETUP_HOME="+g.root)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill(); _, _ = child.Process.Wait() }()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(g.pids); len(b) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("git did not start")
		}
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_, _ = child.Process.Wait()
	if g.failures() != 1 {
		t.Fatalf("failures=%d", g.failures())
	}
}
