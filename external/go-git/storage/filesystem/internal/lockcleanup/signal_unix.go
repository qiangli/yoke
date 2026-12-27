// Modified for yoke; the changes are described in README.yoke.md.

//go:build unix

package lockcleanup

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// Register only while the process owns locks. One receiver cleans all concurrent
// commands before restoring the embedding process's previous signal handling.
var indexSignals struct {
	sync.Mutex
	locks map[*func()]bool
	ch    chan os.Signal
}

func Register(create func() (func(), error)) (func(), error) {
	indexSignals.Lock()
	defer indexSignals.Unlock()
	if indexSignals.ch == nil {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
		if !signal.Ignored(syscall.SIGHUP) {
			signal.Notify(ch, syscall.SIGHUP)
		}
		indexSignals.ch = ch
		indexSignals.locks = make(map[*func()]bool)
		go relayIndexSignal(ch)
	}
	cleanup, err := create()
	if err != nil {
		stopIndexSignalsIfIdle()
		return nil, err
	}
	lock := &cleanup
	indexSignals.locks[lock] = true
	return func() {
		indexSignals.Lock()
		defer indexSignals.Unlock()
		cleanup()
		delete(indexSignals.locks, lock)
		stopIndexSignalsIfIdle()
	}, nil
}

func stopIndexSignalsIfIdle() {
	if len(indexSignals.locks) == 0 && indexSignals.ch != nil {
		signal.Stop(indexSignals.ch)
		close(indexSignals.ch)
		indexSignals.ch = nil
	}
}

func relayIndexSignal(ch chan os.Signal) {
	sig, ok := <-ch
	if !ok {
		return
	}
	indexSignals.Lock()
	if indexSignals.ch == ch {
		for lock := range indexSignals.locks {
			(*lock)()
		}
		signal.Stop(ch)
		indexSignals.ch = nil
	}
	indexSignals.Unlock()
	p, err := os.FindProcess(os.Getpid())
	if err == nil {
		_ = p.Signal(sig)
	}
}
