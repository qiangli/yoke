package agentpty

import (
	"runtime"
	"strconv"
	"sync"
	"testing"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

//go:noinline
func growStack(n int) byte {
	var pad [1024]byte
	pad[n%1024] = byte(n)
	if n == 0 {
		return pad[0]
	}
	return growStack(n-1) + pad[n%1024]
}

// The terminal library asked the kernel for the new terminal's number through
// an address that went stale when the goroutine's stack moved in between. The
// number then stayed 0 and the tool was started on /dev/pts/0, a terminal of
// another session: it never read a line of ours. The collector moves a stack
// when it shrinks it, so open terminals from freshly grown stacks while it
// runs, and compare each name with what the kernel says.
func TestOpenedTerminalIsOurOwn(t *testing.T) {
	stop := make(chan struct{})
	var collector sync.WaitGroup
	collector.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC()
			}
		}
	})
	defer collector.Wait()
	defer close(stop)

	for i := range 3000 {
		growStack(64)
		ptmx, tty, err := pty.Open()
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		n, err := unix.IoctlGetInt(int(ptmx.Fd()), unix.TIOCGPTN)
		name := tty.Name()
		_ = tty.Close()
		_ = ptmx.Close()
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		if want := "/dev/pts/" + strconv.Itoa(n); name != want {
			t.Fatalf("open %d: got %s, our terminal is %s", i, name, want)
		}
	}
}
