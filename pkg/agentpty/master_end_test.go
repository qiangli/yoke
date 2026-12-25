//go:build !windows

package agentpty

import (
	"errors"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/creack/pty/v2"
)

// TestMasterEndReaderCutsParkedRead pins the mechanism behind the rc.60
// Linux-lane fix: a master read parked in the kernel on a silent session is
// not ended by close (measured: a blocking pty read stays parked after the
// master is closed on this host too), and on Linux the unreaped session
// leader keeps the master readable after the kill. The reader must cut the
// parked read as soon as the kill escalation marks the session ended.
func TestMasterEndReaderCutsParkedRead(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	ptmx, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = ptmx.Close()
	})
	var dead atomic.Bool
	r := &masterEndReader{f: ptmx, dead: dead.Load}
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 64)
		_, err := r.Read(buf)
		done <- err
	}()
	// Let the read park in the kernel, then end the session the way the
	// kill escalation does.
	time.Sleep(300 * time.Millisecond)
	dead.Store(true)
	select {
	case err := <-done:
		if !errors.Is(err, errSessionKilled) {
			t.Fatalf("parked read ended with %v, want errSessionKilled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("parked master read was not cut after the session ended")
	}
}
