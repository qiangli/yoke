//go:build !windows

package feed

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/feed/gitstore"
)

// fakeGit replaces the store's git for the network commands only. Every clone
// or fetch is logged. In "hang" mode it starts a helper that never answers.
type fakeGit struct {
	t                   *testing.T
	root, log, pids, md string
}

func useFakeGit(t *testing.T) *fakeGit {
	t.Helper()
	root := gitTestEnv(t)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not available")
	}
	f := &fakeGit{t: t, root: root, log: filepath.Join(root, "net.log"), pids: filepath.Join(root, "helpers.pid"), md: filepath.Join(root, "mode")}
	script := filepath.Join(root, "fakegit")
	body := `#!/bin/sh
case " $* " in
*" clone "*|*" fetch "*|*" push "*)
	echo x >>'` + f.log + `'
	case "$(cat '` + f.md + `' 2>/dev/null)" in
	hang) sleep 60 & echo $! >>'` + f.pids + `'; wait ;;
	fail) echo 'fatal: Authentication failed token=s3cret' >&2; exit 128 ;;
	leave) sleep 60 & echo $! >>'` + f.pids + `' ;;
	leavefail) sleep 60 & echo $! >>'` + f.pids + `'; exit 128 ;;
	esac ;;
esac
exec '` + real + `' "$@"
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	prev := gitstore.Bin
	gitstore.Bin = func() string { return script }
	t.Cleanup(func() {
		gitstore.Bin = prev
		for _, pid := range f.helpers() {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return f
}

func (f *fakeGit) mode(m string) {
	if err := os.WriteFile(f.md, []byte(m), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeGit) tries() int {
	b, _ := os.ReadFile(f.log)
	return strings.Count(string(b), "x")
}

func (f *fakeGit) helpers() (out []int) {
	b, _ := os.ReadFile(f.pids)
	for _, s := range strings.Fields(string(b)) {
		if n, err := strconv.Atoi(s); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func (f *fakeGit) noHelperLeft() {
	f.t.Helper()
	for _, pid := range f.helpers() {
		deadline := time.Now().Add(3 * time.Second)
		for syscall.Kill(pid, 0) == nil {
			if time.Now().After(deadline) {
				f.t.Fatalf("helper %d is still running", pid)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func (f *fakeGit) store(name string) string {
	f.t.Helper()
	store := filepath.Join(f.root, name+".git")
	runGitTest(f.t, "init", "--bare", "--initial-branch=discussion", store)
	if err := PutGitStoreFile(f.t.Context(), store, "rooms/r1/msg/"+name+".json", []byte("{}")); err != nil {
		f.t.Fatal(err)
	}
	return store
}

func visitNames(ctx context.Context, store string) (got []string, err error) {
	err = VisitStoreFilesWithin(ctx, store, "rooms", 1024, 0, func(path string, _ []byte) error {
		got = append(got, filepath.Base(path))
		return ErrStoreFilePending // stays visible on every read
	})
	return got, err
}

func fastTimeout(t *testing.T, d time.Duration) {
	prev := StoreFetchTimeout
	StoreFetchTimeout = d
	t.Cleanup(func() { StoreFetchTimeout = prev })
}

func fakeClock(t *testing.T) func(time.Duration) {
	at := time.Now()
	prev := syncNow
	syncNow = func() time.Time { return at }
	t.Cleanup(func() { syncNow = prev })
	return func(d time.Duration) { at = at.Add(d) }
}

// Many readers of several stores, one helper that never answers: one helper,
// the others use the saved copy at once, and none is left afterwards.
func TestOneFetchAtATimeAndNoHelperLeft(t *testing.T) {
	f := useFakeGit(t)
	stores := []string{f.store("a"), f.store("b"), f.store("c")}
	for _, s := range stores {
		if _, err := visitNames(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	before := f.tries()
	f.mode("hang")
	fastTimeout(t, time.Second)
	var wg sync.WaitGroup
	for i := range 9 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			got, err := visitNames(context.Background(), stores[i%3])
			if len(got) != 1 {
				t.Errorf("saved copy not read: %v %v", got, err)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("read took %v", d)
			}
		}()
	}
	wg.Wait()
	// The stores are local paths, each its own credential source; the lock
	// is still one per computer.
	if n := len(f.helpers()); n != 1 {
		t.Fatalf("%d helpers started, want 1", n)
	}
	if n := f.tries() - before; n != 1 {
		t.Fatalf("%d tries, want 1", n)
	}
	f.noHelperLeft()
}

func TestFailedFetchWaits1_5_15_60MinutesAcrossRestarts(t *testing.T) {
	f := useFakeGit(t)
	advance := fakeClock(t)
	store := f.store("a")
	if _, err := visitNames(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	f.mode("fail")
	want := f.tries()
	read := func(tried bool) {
		t.Helper()
		if tried {
			want++
		}
		got, err := visitNames(t.Context(), store) // state is read from disk each time
		var ns *NotSyncedError
		if !errors.As(err, &ns) || len(got) != 1 {
			t.Fatalf("got %v, %v; want the saved copy and not-synced", got, err)
		}
		msg := err.Error()
		if ns.LastGood.IsZero() || !strings.Contains(msg, "bashy profile storage verify --address") || strings.Contains(msg, "s3cret") || strings.Contains(msg, "\n") {
			t.Fatalf("bad line: %q", msg)
		}
		if f.tries() != want {
			t.Fatalf("tries = %d, want %d", f.tries(), want)
		}
	}
	read(true)
	for _, d := range []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, time.Hour} {
		advance(d - time.Second)
		read(false)
		advance(time.Second)
		read(true)
	}
	// Success resets: the next failure waits one minute again.
	advance(time.Hour)
	f.mode("")
	want++
	if _, err := visitNames(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	f.mode("fail")
	read(true)
	advance(time.Minute)
	read(true)
}

// A process killed during its try has already counted it.
func TestTryIsReservedBeforeItStarts(t *testing.T) {
	f := useFakeGit(t)
	store := f.store("a")
	f.mode("hang")
	fastTimeout(t, time.Second)
	done := make(chan struct{})
	go func() { defer close(done); _, _ = visitNames(context.Background(), store) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(f.helpers()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no try")
		}
		time.Sleep(10 * time.Millisecond)
	}
	st := readSyncState(syncStatePath(t, store))
	if st.Failures != 1 || !st.Next.After(time.Now()) {
		t.Fatalf("not reserved: %+v", st)
	}
	<-done
	f.noHelperLeft()
}

func syncStatePath(t *testing.T, store string) string {
	dir, err := syncDir()
	if err != nil {
		t.Fatal(err)
	}
	return stateFile(dir, store)
}

// Stores of one host share the delay; another store's success must not let a
// broken one go back to a one-minute retry for ever.
func TestHostSharesTheDelay(t *testing.T) {
	gitTestEnv(t)
	advance := fakeClock(t)
	dir := t.TempDir()
	const good, bad = "https://example.invalid/o/good.git", "https://EXAMPLE.invalid/o/bad.git"
	tries := 0
	try := func(remote string, fail bool) error {
		return syncStore(t.Context(), remote, dir, func(context.Context) error {
			tries++
			if fail {
				return errors.New("no")
			}
			return nil
		})
	}
	if try(bad, true) == nil || try(good, false) == nil || tries != 1 {
		t.Fatalf("the host's delay was not shared: %d tries", tries)
	}
	advance(time.Minute)
	if try(good, false) != nil || try(bad, true) == nil || tries != 3 {
		t.Fatal("expected both to be tried after the delay")
	}
	advance(2 * time.Minute)
	if try(bad, true) == nil || tries != 3 {
		t.Fatal("the broken store must now wait five minutes")
	}
}

// A person's direct try ignores the delay once and clears it on success; an
// agent never passes it.
func TestDirectTry(t *testing.T) {
	gitTestEnv(t)
	const remote = "https://example.invalid/o/r.git"
	_ = syncStore(t.Context(), remote, t.TempDir(), func(context.Context) error { return errors.New("no") })
	if _, _, err := BeginDirectFetch(t.Context(), remote, true); err == nil {
		t.Fatal("an agent passed the delay")
	}
	_, done, err := BeginDirectFetch(t.Context(), remote, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := BeginDirectFetch(t.Context(), remote, false); err == nil {
		t.Fatal("two tries at once")
	}
	done(true, true)
	_, done, err = BeginDirectFetch(t.Context(), remote, true)
	if err != nil {
		t.Fatalf("success did not clear the delay: %v", err)
	}
	done(true, false)
}

// The outer runner ends bashy with SIGTERM: git's whole group goes with it.
func TestNoHelperLeftWhenTheCallerIsTerminated(t *testing.T) {
	if store := os.Getenv("SYNC_TEST_STORE"); store != "" {
		_, _ = visitNames(context.Background(), store)
		return
	}
	f := useFakeGit(t)
	store := f.store("a")
	f.mode("hang")
	cmd := exec.Command(os.Args[0], "-test.run=^TestNoHelperLeftWhenTheCallerIsTerminated$")
	// The child inherits HOME and BASHY_HOME; it needs the fake git too.
	cmd.Env = append(os.Environ(), "SYNC_TEST_STORE="+store, "SYNC_TEST_GIT="+filepath.Join(f.root, "fakegit"))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(f.helpers()) == 0 {
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("no try")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("the caller must still end with the signal")
	}
	f.noHelperLeft()
}

func init() {
	if bin := os.Getenv("SYNC_TEST_GIT"); bin != "" {
		gitstore.Bin = func() string { return bin }
	}
}

// A delay that cannot be read is not a licence to try.
func TestUnreadableDelayStateAllowsNoTry(t *testing.T) {
	gitTestEnv(t)
	const remote = "https://example.invalid./o/r.git"
	dir, err := syncDir()
	if err != nil {
		t.Fatal(err)
	}
	if stateFile(dir, remote) != stateFile(dir, "git@EXAMPLE.invalid:o/other.git") {
		t.Fatal("spellings of one host do not share a delay")
	}
	if err := os.WriteFile(stateFile(dir, remote), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = syncStore(t.Context(), remote, t.TempDir(), func(context.Context) error {
		t.Error("tried with an unreadable delay")
		return nil
	})
	if err == nil {
		t.Fatal("want not-synced")
	}
	if _, _, err := BeginDirectFetch(t.Context(), remote, true); err == nil {
		t.Fatal("an agent passed an unreadable delay")
	}
	_, done, err := BeginDirectFetch(t.Context(), remote, false)
	if err != nil {
		t.Fatal(err)
	}
	done(true, true) // the person's successful try repairs it
	if _, err := os.Stat(stateFile(dir, remote)); !os.IsNotExist(err) {
		t.Fatalf("state kept: %v", err)
	}
}

// With no saved copy and another process fetching, a reader neither fetches
// nor passes for synced.
func TestBusyWithNoCopyIsNeverSynced(t *testing.T) {
	f := useFakeGit(t)
	store := f.store("a")
	before := f.tries()
	dir, err := syncDir()
	if err != nil {
		t.Fatal(err)
	}
	lock, err := lockFetch(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	_, err = visitNames(t.Context(), store)
	var ns *NotSyncedError
	if !errors.As(err, &ns) || !ns.LastGood.IsZero() || f.tries() != before {
		t.Fatalf("err = %v, tries %d -> %d", err, before, f.tries())
	}
}
