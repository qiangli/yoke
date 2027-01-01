package agentpty

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *syncBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func TestVerifiedEnterRequiresMatchingScreenAndUnsentComposer(t *testing.T) {
	const expected = "[alice] check sprint 994"

	t.Run("no_screen", func(t *testing.T) {
		var ptyBuf bytes.Buffer
		guard := NewDialogGuard(nil)
		err := guard.HandleControlFrame(&ptyBuf, VerifiedEnterFrame("stale-key", expected))
		if !errors.Is(err, ErrEnterUnverified) {
			t.Fatalf("err = %v, want ErrEnterUnverified", err)
		}
		if !strings.Contains(err.Error(), "no screen") {
			t.Fatalf("err = %q, want reason mentioning no screen", err.Error())
		}
		if ptyBuf.Len() != 0 {
			t.Fatalf("wrote %q with no observed screen", ptyBuf.String())
		}
	})

	t.Run("empty_composer", func(t *testing.T) {
		emptyScreen := "Worked for 12s\r\n› \r\n? for shortcuts\r\n"
		for _, key := range []string{"stale-key", WaitScreenKey(emptyScreen)} {
			var ptyBuf bytes.Buffer
			guard := NewDialogGuard(nil)
			guard.ObserveScreen(emptyScreen)
			err := guard.HandleControlFrame(&ptyBuf, VerifiedEnterFrame(key, expected))
			if !errors.Is(err, ErrEnterUnverified) {
				t.Fatalf("key=%q: err = %v, want ErrEnterUnverified", key, err)
			}
			if !strings.Contains(err.Error(), "empty") {
				t.Fatalf("key=%q: err = %q, want reason mentioning empty composer", key, err.Error())
			}
			if ptyBuf.Len() != 0 {
				t.Fatalf("key=%q: wrote %q on empty composer", key, ptyBuf.String())
			}
		}
	})

	t.Run("other_text_in_composer", func(t *testing.T) {
		otherScreen := "Worked for 12s\r\n› git status --short\r\n? for shortcuts\r\n"
		for _, key := range []string{"stale-key", WaitScreenKey(otherScreen)} {
			var ptyBuf bytes.Buffer
			guard := NewDialogGuard(nil)
			guard.ObserveScreen(otherScreen)
			err := guard.HandleControlFrame(&ptyBuf, VerifiedEnterFrame(key, expected))
			if !errors.Is(err, ErrEnterUnverified) {
				t.Fatalf("key=%q: err = %v, want ErrEnterUnverified", key, err)
			}
			if !strings.Contains(err.Error(), "other text") {
				t.Fatalf("key=%q: err = %q, want reason mentioning other text", key, err.Error())
			}
			if ptyBuf.Len() != 0 {
				t.Fatalf("key=%q: wrote %q when composer held other text", key, ptyBuf.String())
			}
		}
	})

	t.Run("unknown_composer_state", func(t *testing.T) {
		unkScreen := "starting custom harness...\r\nloading plugins\r\n"
		var ptyBuf bytes.Buffer
		guard := NewDialogGuard(nil)
		guard.ObserveScreen(unkScreen)
		err := guard.HandleControlFrame(&ptyBuf, VerifiedEnterFrame(WaitScreenKey(unkScreen), expected))
		if !errors.Is(err, ErrEnterUnverified) {
			t.Fatalf("err = %v, want ErrEnterUnverified", err)
		}
		if !strings.Contains(err.Error(), "unknown") {
			t.Fatalf("err = %q, want reason mentioning unknown state", err.Error())
		}
		if ptyBuf.Len() != 0 {
			t.Fatalf("wrote %q on unknown screen", ptyBuf.String())
		}
	})

	t.Run("screen_key_mismatch_and_match", func(t *testing.T) {
		validScreen := "Worked for 12s\r\n› " + expected + "\r\n? for shortcuts\r\n"
		var ptyBuf bytes.Buffer
		guard := NewDialogGuard(nil)
		guard.ObserveScreen(validScreen)

		for _, badKey := range []string{"", "stale-key"} {
			err := guard.HandleControlFrame(&ptyBuf, VerifiedEnterFrame(badKey, expected))
			if !errors.Is(err, ErrEnterUnverified) {
				t.Fatalf("badKey=%q: err = %v, want ErrEnterUnverified", badKey, err)
			}
			if ptyBuf.Len() != 0 {
				t.Fatalf("badKey=%q: wrote %q on mismatched screen key", badKey, ptyBuf.String())
			}
		}

		if err := guard.HandleControlFrame(&ptyBuf, VerifiedEnterFrame(WaitScreenKey(validScreen), expected)); err != nil {
			t.Fatalf("matching screen key and expected text failed: %v", err)
		}
		if ptyBuf.String() != "\r" {
			t.Fatalf("ptyBuf = %q, want single '\\r'", ptyBuf.String())
		}
	})

	t.Run("file_and_unverified_fallback_never_execute", func(t *testing.T) {
		validScreen := "Worked for 12s\r\n› " + expected + "\r\n? for shortcuts\r\n"
		frame := VerifiedEnterFrame(WaitScreenKey(validScreen), expected)
		rawLine := strings.TrimSuffix(frame, "\n")

		var ptyBuf bytes.Buffer
		if err := writePTYControlLine(&ptyBuf, rawLine); !errors.Is(err, ErrEnterUnverified) {
			t.Fatalf("writePTYControlLine err = %v, want ErrEnterUnverified", err)
		}
		if ptyBuf.Len() != 0 {
			t.Fatalf("writePTYControlLine wrote %q", ptyBuf.String())
		}

		ctlFile := filepath.Join(t.TempDir(), "fallback.ctl")
		if err := os.WriteFile(ctlFile, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := SendSystemFrame(ctlFile, frame); !errors.Is(err, ErrEnterUnverified) {
			t.Fatalf("SendSystemFrame regular file err = %v, want ErrEnterUnverified", err)
		}

		// Even if a verified-Enter frame is present in a tailed fallback file, tailPTYControlFile drops it.
		if err := os.WriteFile(ctlFile, []byte(frame+"hello\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gotCh := make(chan string, 4)
		go tailPTYControlFile(ctlFile, func(line string) error {
			gotCh <- line
			return nil
		})
		select {
		case got := <-gotCh:
			if got != "hello" {
				t.Fatalf("tailPTYControlFile forwarded %q, want only plain line \"hello\"", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for plain line from tailPTYControlFile")
		}
		_ = os.Remove(ctlFile)
	})

	t.Run("live_socket_enforces_checks_and_returns_reason", func(t *testing.T) {
		sockDir, err := os.MkdirTemp("", "hl-")
		if err != nil {
			t.Fatal(err)
		}
		sockPath := filepath.Join(sockDir, "c.sock")
		t.Cleanup(func() {
			_ = os.Remove(sockPath)
			_ = os.Remove(sockDir)
		})

		var ptyOut syncBuffer
		guard := NewDialogGuard(nil)
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go guard.ServeControlListener(ln, &ptyOut)

		// 1. No screen on socket -> refused with reason, nothing written.
		if err := SendSystemFrame(sockPath, VerifiedEnterFrame("stale-key", expected)); !errors.Is(err, ErrEnterUnverified) || !strings.Contains(err.Error(), "no screen") {
			t.Fatalf("no screen socket err = %v, want ErrEnterUnverified with no screen reason", err)
		}
		if ptyOut.Len() != 0 {
			t.Fatalf("wrote %q with no screen", ptyOut.String())
		}

		// 2. Empty composer on socket -> refused with reason, nothing written.
		emptyScreen := "Worked for 12s\r\n› \r\n? for shortcuts\r\n"
		guard.ObserveScreen("\x1b[2J" + emptyScreen)
		if err := SendSystemFrame(sockPath, VerifiedEnterFrame(WaitScreenKey(emptyScreen), expected)); !errors.Is(err, ErrEnterUnverified) || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("empty composer socket err = %v, want ErrEnterUnverified with empty reason", err)
		}
		if ptyOut.Len() != 0 {
			t.Fatalf("wrote %q on empty composer", ptyOut.String())
		}

		// 3. Other text on socket -> refused with reason, nothing written.
		otherScreen := "Worked for 12s\r\n› echo hi\r\n? for shortcuts\r\n"
		guard.ObserveScreen("\x1b[2J" + otherScreen)
		if err := SendSystemFrame(sockPath, VerifiedEnterFrame(WaitScreenKey(otherScreen), expected)); !errors.Is(err, ErrEnterUnverified) || !strings.Contains(err.Error(), "other text") {
			t.Fatalf("other text socket err = %v, want ErrEnterUnverified with other text reason", err)
		}
		if ptyOut.Len() != 0 {
			t.Fatalf("wrote %q on other text", ptyOut.String())
		}

		// 4. Matching screen key and expected text -> confirmed and writes single '\r'.
		validScreen := "Worked for 12s\r\n› " + expected + "\r\n? for shortcuts\r\n"
		guard.ObserveScreen("\x1b[2J" + validScreen)
		if err := SendSystemFrame(sockPath, VerifiedEnterFrame("stale-key", expected)); !errors.Is(err, ErrEnterUnverified) {
			t.Fatalf("stale key socket err = %v, want ErrEnterUnverified", err)
		}
		if ptyOut.Len() != 0 {
			t.Fatalf("wrote %q on stale key", ptyOut.String())
		}
		if err := SendSystemFrame(sockPath, VerifiedEnterFrame(WaitScreenKey(validScreen), expected)); err != nil {
			t.Fatalf("matching verified Enter over socket failed: %v", err)
		}
		if ptyOut.String() != "\r" {
			t.Fatalf("ptyOut = %q, want \"\\r\"", ptyOut.String())
		}
	})
}
