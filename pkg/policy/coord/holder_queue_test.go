package coord

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/principal"
)

// holdPath takes a kernel-locked hold on a folder, as `bashy claim path:DIR`.
func holdPath(t *testing.T, dir, project string, who principal.Ref) (c *Claim, release func()) {
	t.Helper()
	g, lock, err := (store{dir}).attachedWait(context.Background(), Request{Ref: Ref{Kind: "path", Name: project}, Holder: who, Mode: ModeAttached})
	if err != nil {
		t.Fatal(err)
	}
	return g.Claim, func() {
		if err := ReleaseAttached(dir, g.Claim, lock); err != nil {
			t.Error(err)
		}
	}
}

// The git gate asks at each commit. Who waits for the holder does not stand
// before it, and gets its turn when the holder is done.
func TestHolderIsNotQueuedBehindItsWaiter(t *testing.T) {
	dir, project := t.TempDir(), t.TempDir()
	a, b := principal.Ref{Name: "a", Episode: "a1"}, principal.Ref{Name: "b", Episode: "b1"}
	c := principal.Ref{Name: "c", Episode: "c1"}
	_, release := holdPath(t, dir, project, a)
	done := make(chan error, 1)
	go func() {
		g, lock, err := (store{dir}).attachedWait(context.Background(), Request{Ref: Ref{Kind: "path", Name: project}, Holder: b, Mode: ModeAttached, Wait: 5 * time.Second})
		if err == nil {
			err = ReleaseAttached(dir, g.Claim, lock)
		}
		done <- err
	}()
	for rows, end := []Waiter(nil), time.Now().Add(5*time.Second); len(rows) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nobody waits")
		}
		var err error
		if rows, err = readQueue(dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := enforce(dir, []string{project}, a, "git commit", false); err != nil {
		t.Errorf("the holder is refused: %v", err)
	}
	if own, _ := (fileBackend{dir: dir}).Load(holderKey(a)); own != nil {
		t.Errorf("a claim that outlives the hold: %+v", own)
	}
	if err := enforce(dir, []string{project}, c, "git commit", false); err == nil {
		t.Error("a third one is not refused")
	}
	release()
	if err := <-done; err != nil {
		t.Errorf("the waiter: %v", err)
	}
}

// A record that outlived its process is no hold, though somebody has the lock
// again and has not written a record yet.
func TestRecordOfDeadProcessIsNoHold(t *testing.T) {
	dir, project := t.TempDir(), t.TempDir()
	a := principal.Ref{Name: "a", Episode: "a1"}
	c, release := holdPath(t, dir, project, a)
	defer release()
	gone := exec.Command(os.Args[0], "-test.run=^$")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	for _, pid := range []int{gone.Process.Pid, 0} {
		c.PID = pid
		if err := writeClaim(fileBackend{dir: dir}.path(c.key()), c); err != nil {
			t.Fatal(err)
		}
		if covered, err := underOwnHold(dir, projectPaths([]string{project}), a); err != nil || covered {
			t.Errorf("process %d: %v, %v", pid, covered, err)
		}
	}
}

// What somebody else claims too does not pass on the strength of an own hold.
func TestHoldDoesNotPassWhatAnotherClaims(t *testing.T) {
	dir, project, other := t.TempDir(), t.TempDir(), t.TempDir()
	a, b := principal.Ref{Name: "a", Episode: "a1"}, principal.Ref{Name: "b", Episode: "b1"}
	if _, err := Acquire(dir, []string{project}, b, "edit", false); err != nil {
		t.Fatal(err)
	}
	c, release := holdPath(t, dir, other, a)
	defer release()
	c.Members = append(c.Members, project)
	if err := writeClaim(fileBackend{dir: dir}.path(c.key()), c); err != nil {
		t.Fatal(err)
	}
	if err := enforce(dir, []string{other}, a, "git commit", false); err != nil {
		t.Errorf("the own folder: %v", err)
	}
	if err := enforce(dir, []string{project}, a, "git commit", false); err == nil {
		t.Error("passed against b's claim")
	}
}

// A project claim that names more than the hold covers keeps all of its roots.
func TestHoldDoesNotNarrowTheProjectClaim(t *testing.T) {
	dir, project, other := t.TempDir(), t.TempDir(), t.TempDir()
	a := principal.Ref{Name: "a", Episode: "a1"}
	both := []string{project, other}
	if _, err := Acquire(dir, both, a, "edit", false); err != nil {
		t.Fatal(err)
	}
	_, release := holdPath(t, dir, project, a)
	for _, roots := range [][]string{{project}, both} {
		if err := enforce(dir, roots, a, "git commit", false); err != nil {
			t.Fatal(err)
		}
	}
	release()
	if own, _ := (fileBackend{dir: dir}).Load(holderKey(a)); own == nil || len(own.Roots) != 2 {
		t.Errorf("the project claim: %+v", own)
	}
}

// A damaged queue stays an error, also for who holds the place.
func TestHoldDoesNotHideADamagedQueue(t *testing.T) {
	dir, project := t.TempDir(), t.TempDir()
	a := principal.Ref{Name: "a", Episode: "a1"}
	_, release := holdPath(t, dir, project, a)
	defer release()
	if err := os.WriteFile(filepath.Join(dir, "waiters.queue"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := enforce(dir, []string{project}, a, "git commit", false); err == nil {
		t.Error("passed over a damaged queue")
	}
	if err := os.Remove(filepath.Join(dir, "waiters.queue")); err != nil {
		t.Fatal(err)
	}
}

// Nor is an error in the caller's own project claim hidden by its hold.
func TestHoldDoesNotHideAnUnreadableClaim(t *testing.T) {
	dir, project := t.TempDir(), t.TempDir()
	a := principal.Ref{Name: "a", Episode: "a1"}
	if _, err := Acquire(dir, []string{project, t.TempDir()}, a, "work", false); err != nil {
		t.Fatal(err)
	}
	_, release := holdPath(t, dir, project, a)
	defer release()
	own := (fileBackend{dir: dir}).path(holderKey(a))
	if err := os.Chmod(own, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(own, 0o600)
	if _, err := os.ReadFile(own); err == nil {
		t.Skip("this user may read everything")
	}
	if err := enforce(dir, []string{project}, a, "git commit", false); err == nil {
		t.Error("passed over an unreadable claim")
	}
}
