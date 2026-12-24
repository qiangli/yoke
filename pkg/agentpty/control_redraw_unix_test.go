//go:build unix

package agentpty

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func shortCtlSock(t *testing.T) string {
	t.Helper()
	// Keep the socket path under macOS's 103-byte Unix socket limit.
	dir, err := os.MkdirTemp("/tmp", "ap-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "ctl.sock")
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func waitForSock(t *testing.T, sock string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("control socket %s did not appear", sock)
}

func waitForOutput(t *testing.T, out *syncBuf, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(out.String(), want) {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q in output:\n%s", want, out.String())
}

func TestRunKeyboardAcquireCanonicalGetsNoCtrlL(t *testing.T) {
	sock := shortCtlSock(t)
	var out syncBuf
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Canonical mode (default). Print READY, then read one line (up to Enter)
	// and print its exact hex bytes so a leading Ctrl-L (0x0c) cannot hide.
	script := `echo READY; b=$(dd bs=16 count=1 2>/dev/null | od -An -tx1 | tr -d ' \n'); echo "BYTES=$b"`
	done := make(chan error, 1)
	go func() {
		_, _, err := Run(exec.CommandContext(ctx, "/bin/sh", "-c", script), &out, Options{
			CtlSock: sock,
			Capture: true,
		})
		done <- err
	}()

	waitForSock(t, sock)
	waitForOutput(t, &out, "READY", 5*time.Second)

	kb, err := DialKeyboard(sock, "tester")
	if err != nil {
		t.Fatalf("DialKeyboard: %v", err)
	}
	defer func() { _ = kb.Release() }()

	// Flush the canonical line with Enter so any buffered Ctrl-L is emitted.
	if err := kb.WriteKeys([]byte("\r")); err != nil {
		t.Fatalf("WriteKeys: %v", err)
	}
	waitForOutput(t, &out, "BYTES=0a", 5*time.Second)
	if strings.Contains(out.String(), "BYTES=0c") {
		t.Fatalf("canonical PTY received Ctrl-L (0x0c) before Enter:\n%s", out.String())
	}
	cancel()
	<-done
}

func TestRunKeyboardAcquireRawGetsOneCtrlL(t *testing.T) {
	sock := shortCtlSock(t)
	var out syncBuf
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Switch tty to raw mode, print READY, read 1 byte and print it as hex,
	// then wait briefly to prove no second byte arrives.
	script := `stty raw -echo; printf 'READY\r\n'; b=$(dd bs=1 count=1 2>/dev/null | od -An -tx1 | tr -d ' \n'); printf 'BYTE=%s\r\n' "$b"; b2=$( (sleep 0.2; exit 0) & dd bs=1 count=1 2>/dev/null | od -An -tx1 | tr -d ' \n'); printf 'EXTRA=%s\r\n' "$b2"`
	done := make(chan error, 1)
	go func() {
		_, _, err := Run(exec.CommandContext(ctx, "/bin/sh", "-c", script), &out, Options{
			CtlSock: sock,
			Capture: true,
		})
		done <- err
	}()

	waitForSock(t, sock)
	waitForOutput(t, &out, "READY", 5*time.Second)
	// Give stty raw -echo a beat to take effect before acquiring.
	time.Sleep(100 * time.Millisecond)

	kb, err := DialKeyboard(sock, "tester")
	if err != nil {
		t.Fatalf("DialKeyboard: %v", err)
	}
	defer func() { _ = kb.Release() }()

	waitForOutput(t, &out, "BYTE=0c", 5*time.Second)
	// Wait 300ms for any duplicate redraw byte to arrive.
	time.Sleep(300 * time.Millisecond)
	if strings.Contains(out.String(), "EXTRA=0c") {
		t.Fatalf("raw PTY received more than one Ctrl-L:\n%s", out.String())
	}
	cancel()
	<-done
}

func TestKeyboardAcquireDuring4KBTextKeepsTextWhole(t *testing.T) {
	sock := shortCtlSock(t)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	var written syncBuf
	typing := newTypingState()
	srv := newControlServer(typing, &written, func(string) error { return nil })
	srv.raw = func() bool { return true }
	go func() {
		conn, aerr := ln.Accept()
		if aerr == nil {
			srv.serveConn(conn)
		}
	}()

	payload := strings.Repeat("A", 4096)
	textDone := make(chan error, 1)
	go func() {
		textDone <- typing.submitControl(func() error {
			return writePTYControlLineHeld(&written, payload, typing)
		})
	}()

	// Acquire keyboard right in the middle of the 4 KB chunked write.
	time.Sleep(40 * time.Millisecond)
	kb, err := DialKeyboard(sock, "tester")
	if err != nil {
		t.Fatalf("DialKeyboard: %v", err)
	}
	defer func() { _ = kb.Release() }()

	if err := <-textDone; err != nil {
		t.Fatalf("writePTYControlLineHeld: %v", err)
	}
	// Give the waiting Ctrl-L a moment to flush after the text finishes.
	time.Sleep(100 * time.Millisecond)

	got := written.String()
	wantPrefix := payload + "\r"
	if !strings.HasPrefix(got, wantPrefix) {
		idx := strings.IndexByte(got, 0x0c)
		t.Fatalf("4 KB text was split by Ctrl-L (first 0x0c at %d, len=%d)", idx, len(got))
	}
	if n := strings.Count(got, "\x0c"); n != 1 {
		t.Fatalf("want exactly 1 Ctrl-L after the 4 KB text, got %d", n)
	}
}
