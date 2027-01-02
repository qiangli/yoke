//go:build !windows

package feed

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// guardSignals cancels ctx when this process is told to stop, so that a
// running git and its helpers are ended with it. restore then delivers the
// signal again.
func guardSignals(ctx context.Context) (context.Context, func()) {
	var watch []os.Signal
	for _, s := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(s) {
			watch = append(watch, s)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	if len(watch) == 0 {
		return ctx, cancel
	}
	got, quit, done := make(chan os.Signal, 1), make(chan struct{}), make(chan os.Signal, 1)
	signal.Notify(got, watch...)
	go func() {
		select {
		case s := <-got:
			cancel()
			done <- s
		case <-quit:
			select {
			case s := <-got:
				done <- s
			default:
				done <- nil
			}
		}
	}()
	return ctx, func() {
		signal.Stop(got)
		close(quit)
		s := <-done
		cancel()
		if s != nil {
			_ = syscall.Kill(os.Getpid(), s.(syscall.Signal))
		}
	}
}
