//go:build !windows

package agentpty

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// slowSecondFrameConn models the rc.60 compete failure: a loaded server
// goroutine that does not get around to the second frame on a connection
// for seconds. The first frame (the acquire) is processed at once; the
// second (the release) is read from the socket but held before the server
// acts on it, exactly where the frame sits while the goroutine waits for
// the CPU.
type slowSecondFrameConn struct {
	net.Conn
	frames int
	delay  time.Duration
}

func (c *slowSecondFrameConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.frames++
		if c.frames == 2 {
			time.Sleep(c.delay)
		}
	}
	return n, err
}

// TestKeyboardReleaseWaitsForFreedControl pins the contract Release
// promises its callers: when it returns, the server has freed control, so
// the next acquire cannot be refused. The rc.60 run failed bob's acquire
// right after alice's Release returned — Release gave up on a 2 s reply
// deadline while the loaded server had not yet processed the frame.
func TestKeyboardReleaseWaitsForFreedControl(t *testing.T) {
	dir, err := os.MkdirTemp("", "ap")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "r.sock")

	typing := newTypingState()
	srv := newControlServer(typing, discardWriter{}, func(string) error { return nil })
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.serveConn(&slowSecondFrameConn{Conn: c, delay: 3 * time.Second})
		}
	}()

	alice, err := DialKeyboard(sock, "alice")
	if err != nil {
		t.Fatalf("alice acquire: %v", err)
	}
	bob, err := DialKeyboard(sock, "bob")
	var held *KeyboardHeldError
	if !errors.As(err, &held) || held.HeldBy != "alice" {
		t.Fatalf("bob acquire err = %v, want held-by-alice refusal", err)
	}

	if err := alice.Release(); err != nil {
		t.Fatalf("alice release: %v", err)
	}
	bob2, err := DialKeyboard(sock, "bob")
	if err != nil {
		t.Fatalf("bob acquire after release: %v — Release returned before the server freed control", err)
	}
	_ = bob2.Release()
	if bob != nil {
		_ = bob.conn.Close()
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }
