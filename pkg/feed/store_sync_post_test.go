//go:build !windows

package feed

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/feed/gitstore"
)

func lockIsFree(t *testing.T) {
	t.Helper()
	dir, err := syncDir()
	if err != nil {
		t.Fatal(err)
	}
	lock, err := lockFetch(dir)
	if err != nil {
		t.Fatalf("the fetch lock is not free: %v", err)
	}
	_ = lock.Release()
}

// A busy lock is reported even when there is a saved copy to show.
func TestBusyWithASavedCopyIsReported(t *testing.T) {
	f := useFakeGit(t)
	store := f.store("a")
	if _, err := visitNames(t.Context(), store); err != nil {
		t.Fatal(err)
	}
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
	got, err := visitNames(t.Context(), store)
	var ns *NotSyncedError
	if !errors.As(err, &ns) || ns.LastGood.IsZero() || len(got) != 1 || f.tries() != before {
		t.Fatalf("got %v, %v, tries %d -> %d", got, err, before, f.tries())
	}
}

// A state file that parses but holds no try is damaged, not "no delay".
func TestDamagedDelayStateIsNotEmpty(t *testing.T) {
	gitTestEnv(t)
	const remote = "https://example.invalid/o/r.git"
	dir, err := syncDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, damage := range []string{"", "{", "{}", "null", `{"failures":-1}`} {
		if err := os.WriteFile(stateFile(dir, remote), []byte(damage), 0o600); err != nil {
			t.Fatal(err)
		}
		err := syncStore(t.Context(), remote, t.TempDir(), func(context.Context) error {
			t.Errorf("tried with the delay state %q", damage)
			return errors.New("no")
		})
		if err == nil {
			t.Errorf("state %q: want not-synced", damage)
		}
	}
}

// An explicit check counts like any other try.
func TestDirectTryIsReservedAndRecorded(t *testing.T) {
	gitTestEnv(t)
	advance := fakeClock(t)
	const remote = "https://example.invalid/o/r.git"
	path := syncStatePath(t, remote)
	_, done, err := BeginDirectFetch(t.Context(), remote, true)
	if err != nil {
		t.Fatal(err)
	}
	if st := readSyncState(path); st.Failures != 1 || !st.Next.Equal(syncNow().Add(time.Minute)) {
		t.Fatalf("not reserved: %+v", st)
	}
	advance(30 * time.Second)
	done(true, false)
	if st := readSyncState(path); st.Failures != 1 || !st.Failed || !st.Next.Equal(syncNow().Add(time.Minute)) {
		t.Fatalf("failure not recorded: %+v", st)
	}
	if _, _, err := BeginDirectFetch(t.Context(), remote, true); err == nil {
		t.Fatal("an agent passed the delay")
	}
	_, done, err = BeginDirectFetch(t.Context(), remote, false)
	if err != nil {
		t.Fatal(err)
	}
	done(true, false)
	if st := readSyncState(path); st.Failures != 2 || !st.Next.Equal(syncNow().Add(5*time.Minute)) {
		t.Fatalf("second failure: %+v", st)
	}
}

// A check that ended before git ran is no try.
func TestDirectTryThatNeverAskedIsNotCounted(t *testing.T) {
	gitTestEnv(t)
	const remote = "https://example.invalid/o/r.git"
	_, done, err := BeginDirectFetch(t.Context(), remote, true)
	if err != nil {
		t.Fatal(err)
	}
	done(false, false)
	if _, err := os.Stat(syncStatePath(t, remote)); !os.IsNotExist(err) {
		t.Fatalf("counted: %v", err)
	}
}

// A check that is killed has already counted, and leaves the lock free.
func TestInterruptedDirectTryCounts(t *testing.T) {
	const remote = "https://example.invalid/o/r.git"
	if os.Getenv("SYNC_TEST_DIRECT") != "" {
		if _, _, err := BeginDirectFetch(context.Background(), remote, false); err != nil {
			os.Exit(1)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
	gitTestEnv(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestInterruptedDirectTryCounts$")
	cmd.Env = append(os.Environ(), "SYNC_TEST_DIRECT=1")
	if err := cmd.Run(); err == nil || cmd.ProcessState.Exited() {
		t.Fatalf("the child was not killed: %v", err)
	}
	if st := readSyncState(syncStatePath(t, remote)); st.Failures != 1 {
		t.Fatalf("not counted: %+v", st)
	}
	lockIsFree(t)
	if _, _, err := BeginDirectFetch(t.Context(), remote, true); err == nil {
		t.Fatal("an agent passed the delay")
	}
}

func sendClones(t *testing.T, store string) []string {
	t.Helper()
	base, err := gitStoreDir(store)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := filepath.Glob(filepath.Join(base, "send-*"))
	return out
}

func remoteFiles(t *testing.T, store string) string {
	return runGitTest(t, "--git-dir", store, "ls-tree", "-r", "--name-only", "HEAD")
}

func post(store, name string) error {
	return PutGitStoreFile(context.Background(), store, "rooms/r1/msg/"+name+".json", []byte("{}"))
}

// Posting keeps the same delay: while the host is held nothing is tried,
// nothing looks delivered and the error says how to try again.
func TestPostKeepsTheHostDelay(t *testing.T) {
	f := useFakeGit(t)
	advance := fakeClock(t)
	store := f.store("a")
	f.mode("fail")
	before := f.tries()
	if err := post(store, "b"); err == nil {
		t.Fatalf("err = %v", err)
	}
	if st := readSyncState(syncStatePath(t, store)); st.Failures != 1 || !st.Failed {
		t.Fatalf("failure not recorded: %+v", st)
	}
	tried := f.tries()
	if tried == before {
		t.Fatal("no try")
	}
	f.mode("")
	err := post(store, "b")
	if err == nil || !strings.Contains(err.Error(), gitstore.VerifyCommand(store)) || !strings.Contains(err.Error(), "not sent") {
		t.Fatalf("held post: %v", err)
	}
	if f.tries() != tried || len(sendClones(t, store)) != 0 || strings.Contains(remoteFiles(t, store), "b.json") {
		t.Fatalf("a held post did something: tries %d -> %d, %v", tried, f.tries(), sendClones(t, store))
	}
	// Reading shares that delay.
	var ns *NotSyncedError
	if _, err := visitNames(t.Context(), store); !errors.As(err, &ns) || f.tries() != tried {
		t.Fatalf("read while held: %v", err)
	}
	advance(time.Minute)
	if err := post(store, "b"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(remoteFiles(t, store), "b.json") {
		t.Fatal("not delivered")
	}
	if _, err := os.Stat(syncStatePath(t, store)); !os.IsNotExist(err) {
		t.Fatalf("success did not clear the delay: %v", err)
	}
}

// A post the store answered, but refused for its content, is no host failure.
func TestPathConflictDoesNotHoldTheHost(t *testing.T) {
	f := useFakeGit(t)
	store := f.store("a")
	err := PutGitStoreFile(t.Context(), store, "rooms/r1/msg/a.json", []byte("other"))
	if err == nil {
		t.Fatal("want a conflict")
	}
	if err := post(store, "b"); err != nil {
		t.Fatal(err)
	}
}

// Posting takes the computer's lock: it waits a bounded time, then says so.
func TestPostTakesTheFetchLock(t *testing.T) {
	f := useFakeGit(t)
	store := f.store("a")
	prev := sendLockWait
	sendLockWait = 200 * time.Millisecond
	t.Cleanup(func() { sendLockWait = prev })
	dir, err := syncDir()
	if err != nil {
		t.Fatal(err)
	}
	lock, err := lockFetch(dir)
	if err != nil {
		t.Fatal(err)
	}
	before := f.tries()
	err = post(store, "b")
	_ = lock.Release()
	if err == nil || !strings.Contains(err.Error(), "not sent") || f.tries() != before || len(sendClones(t, store)) != 0 {
		t.Fatalf("err = %v, tries %d -> %d", err, before, f.tries())
	}
	if err := post(store, "b"); err != nil {
		t.Fatal(err)
	}
}

// The outer runner's time limit ends bashy with SIGTERM while git's children
// hold its output pipe: they end too, and the lock is free.
func TestOuterLimitEndsPipeHoldersAndFreesTheLock(t *testing.T) {
	if store := os.Getenv("SYNC_TEST_POST"); store != "" {
		_ = post(store, "b")
		return
	}
	for _, op := range []string{"SYNC_TEST_STORE", "SYNC_TEST_POST"} {
		t.Run(op, func(t *testing.T) {
			f := useFakeGit(t)
			store := f.store("a")
			f.mode("hang")
			name := "TestNoHelperLeftWhenTheCallerIsTerminated"
			if op == "SYNC_TEST_POST" {
				name = "TestOuterLimitEndsPipeHoldersAndFreesTheLock"
			}
			cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$")
			cmd.Env = append(os.Environ(), op+"="+store, "SYNC_TEST_GIT="+filepath.Join(f.root, "fakegit"))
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
			start := time.Now()
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err == nil {
				t.Fatal("the caller must still end with the signal")
			}
			// The runner kills bashy 5s after SIGTERM.
			if d := time.Since(start); d > 4*time.Second {
				t.Errorf("ending took %v", d)
			}
			f.noHelperLeft()
			lockIsFree(t)
		})
	}
}

// git ends by itself but a child of it keeps the output pipe open.
func TestPipeHolderAfterGitEnds(t *testing.T) {
	for _, mode := range []string{"leave", "leavefail"} {
		t.Run(mode, func(t *testing.T) {
			f := useFakeGit(t)
			store := f.store("a")
			f.mode(mode)
			start := time.Now()
			_, _ = visitNames(t.Context(), store)
			if d := time.Since(start); d > 15*time.Second || len(f.helpers()) == 0 {
				t.Fatalf("took %v, %d helpers", d, len(f.helpers()))
			}
			f.noHelperLeft()
			lockIsFree(t)
		})
	}
}
