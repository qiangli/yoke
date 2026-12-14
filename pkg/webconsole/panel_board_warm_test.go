// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/board"
)

// The first visitor after a start must not wait for a collection of their own:
// Warm runs one in the background and a request that arrives meanwhile shares it.
func TestBoardCacheWarmIsSharedByTheFirstRequest(t *testing.T) {
	orig := collectBoardFn
	t.Cleanup(func() { collectBoardFn = orig })
	var calls atomic.Int32
	release := make(chan struct{})
	want := &board.Board{}
	collectBoardFn = func(context.Context) (*board.Board, error) {
		calls.Add(1)
		<-release
		return want, nil
	}
	var c boardCache
	c.Warm(context.Background())
	c.Warm(context.Background()) // a second warm-up is a no-op

	got := make(chan *board.Board, 1)
	go func() {
		b, _, err := c.Get(context.Background(), context.Background())
		if err != nil {
			t.Errorf("Get during warm-up: %v", err)
		}
		got <- b
	}()
	select {
	case <-got:
		t.Fatal("Get returned before the warm-up collection finished")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if b := <-got; b != want {
		t.Fatalf("Get returned %p, want the warmed board %p", b, want)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("collector ran %d times, want once shared by warm-up and request", n)
	}
	if b, _, err := c.Get(context.Background(), context.Background()); err != nil || b != want || calls.Load() != 1 {
		t.Fatalf("warm cache was not served: board %p err %v calls %d", b, err, calls.Load())
	}
}

// A failed warm-up caches nothing: the next request collects and reports.
func TestBoardCacheWarmFailureLeavesTheRequestToCollect(t *testing.T) {
	orig := collectBoardFn
	t.Cleanup(func() { collectBoardFn = orig })
	var calls atomic.Int32
	want := &board.Board{}
	collectBoardFn = func(context.Context) (*board.Board, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("collector unavailable")
		}
		return want, nil
	}
	var c boardCache
	c.Warm(context.Background())
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	b, _, err := c.Get(context.Background(), context.Background())
	if err != nil || b != want {
		t.Fatalf("Get after a failed warm-up = %p, %v; want a fresh collection", b, err)
	}
}

// A request that gives up while the warm-up runs returns its own error.
func TestBoardCacheGetHonoursItsContextDuringWarmUp(t *testing.T) {
	orig := collectBoardFn
	t.Cleanup(func() { collectBoardFn = orig })
	release := make(chan struct{})
	collectBoardFn = func(context.Context) (*board.Board, error) {
		<-release
		return &board.Board{}, nil
	}
	var c boardCache
	c.Warm(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, _, err := c.Get(ctx, context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Get = %v, want the request's deadline error", err)
	}
	// Let the warm-up finish before the test restores the collector.
	close(release)
	if _, _, err := c.Get(context.Background(), context.Background()); err != nil {
		t.Fatalf("Get after the warm-up finished: %v", err)
	}
}
