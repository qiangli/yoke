//go:build !windows

package agentpty

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty/v2"
	"golang.org/x/term"
)

// Real-PTY verification for story d1d24fe22ca5: a person types at an outer
// PTY, agentpty.Run (the wrapper helper) forwards those keys to a small
// line-reader (the reader helper) on an inner PTY, and steers arrive over
// the production control socket via BrokerSay. The reader reports every
// submitted line as GOT:<quoted>, so a steer that joins or submits the
// person's line is visible exactly as the reader received it.

const holdPTYEnv = "AGENTPTY_HOLD_PTY_HELPER"

func TestHoldWrapperHelper(t *testing.T) {
	mode := os.Getenv(holdPTYEnv)
	if mode != "wrapper" {
		return
	}
	if v := os.Getenv("AGENTPTY_HOLD_RESUBMIT_MS"); v != "" {
		if ms, err := strconv.Atoi(v); err == nil {
			steerResubmitDelay = time.Duration(ms) * time.Millisecond
			steerEnterDelay = 20 * time.Millisecond
		}
	}
	sock := os.Getenv("AGENTPTY_HOLD_SOCK")
	reader := exec.Command(os.Args[0], "-test.run=^TestHoldReaderHelper$")
	reader.Env = append(os.Environ(), holdPTYEnv+"=reader")
	opts := Options{CtlSock: sock}
	if os.Getenv("AGENTPTY_HOLD_DIALOGS") == "1" {
		opts.Dialogs = NewDialogGuard(nil)
	}
	_, _, _ = Run(reader, nil, opts)
	os.Exit(0)
}

func TestHoldReaderHelper(t *testing.T) {
	if os.Getenv(holdPTYEnv) != "reader" {
		return
	}
	if _, err := term.MakeRaw(0); err != nil {
		os.Exit(2)
	}
	out := func(s string) { _, _ = os.Stdout.WriteString(s) }
	formUp := os.Getenv("AGENTPTY_HOLD_FORM") == "1"
	if formUp {
		out("Do you want to run this command?\r\n\u276f 1. Allow once\r\n  2. Always allow\r\n  3. No\r\n")
	}
	out("READY\r\n")
	if os.Getenv("AGENTPTY_HOLD_QUERY") == "1" {
		// Ask the terminal for its background colour, as TUIs do at
		// startup; the test answers on the outer PTY, playing the
		// terminal (story b80b38a59fde).
		out("\x1b]11;?\x07")
		out("QUERYSENT\r\n")
	}
	var line []byte
	has := os.Getenv("AGENTPTY_HOLD_HAS") == "1" // report the unfinished line too
	paste := false
	buf := make([]byte, 1)
	for {
		n, err := os.Stdin.Read(buf)
		if err != nil || n == 0 {
			os.Exit(0)
		}
		b := buf[0]
		switch {
		case paste:
			if b == 0x1b {
				// Consume the paste-end sequence ESC [ 2 0 1 ~.
				seq := make([]byte, 0, 8)
				for len(seq) < 5 {
					var sb [1]byte
					if _, err := os.Stdin.Read(sb[:]); err != nil {
						os.Exit(0)
					}
					seq = append(seq, sb[0])
					if sb[0] == '~' {
						break
					}
				}
				paste = false
				continue
			}
			if b == '\r' {
				b = '\n'
			}
			line = append(line, b)
		case b == 0x1b:
			// Consume an escape sequence; ESC [ 200 ~ starts a paste.
			// An OSC reply (ESC ] ... BEL) is consumed to its BEL, as a
			// real TUI consumes its terminal replies.
			seq := make([]byte, 0, 8)
			for len(seq) < 64 {
				var sb [1]byte
				if _, err := os.Stdin.Read(sb[:]); err != nil {
					os.Exit(0)
				}
				seq = append(seq, sb[0])
				if seq[0] == ']' {
					if sb[0] == 0x07 {
						break // OSC string ends at BEL
					}
					continue
				}
				if sb[0] == '~' || (sb[0] >= 0x40 && sb[0] <= 0x7e && len(seq) > 1) {
					break
				}
			}
			if string(seq) == "[200~" {
				paste = true
			}
		case b == '\r' || b == '\n':
			if formUp {
				out("ANSWERED:" + strconv.Quote(string(line)) + "\r\n")
				out("\x1b[2J\u276f ask anything\r\n")
				formUp = false
				line = line[:0]
				continue
			}
			out("GOT:" + strconv.Quote(string(line)) + "\r\n")
			line = line[:0]
		case b == 0x0c:
			// Ctrl-L redraw key sent by the control server on keyboard acquire
			// in raw mode (9c5e9ce4); ignore it as a real TUI does.
		case b == 0x03 || b == 0x15:
			out("CLR\r\n")
			line = line[:0]
		case b == 0x7f || b == 0x08:
			if len(line) > 0 {
				line = line[:len(line)-1]
			}
		default:
			line = append(line, b)
			if has {
				out("HAS:" + strconv.Quote(string(line)) + "\r\n")
			}
		}
	}
}

type holdPTY struct {
	t      *testing.T
	master *os.File
	cmd    *exec.Cmd
	sock   string
	mu     sync.Mutex
	buf    strings.Builder
}

func startHoldPTY(t *testing.T) *holdPTY { return startHoldPTYEnv(t) }

func startHoldPTYEnv(t *testing.T, extra ...string) *holdPTY {
	t.Helper()
	short, err := os.MkdirTemp("", "hpty")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	sock := filepath.Join(short, "s.sock")
	cmd := exec.Command(os.Args[0], "-test.run=^TestHoldWrapperHelper$")
	cmd.Env = append(os.Environ(),
		holdPTYEnv+"=wrapper",
		"AGENTPTY_HOLD_SOCK="+sock,
		"AGENTPTY_HOLD_RESUBMIT_MS=800",
	)
	cmd.Env = append(cmd.Env, extra...)
	master, err := pty.Start(cmd)
	if err != nil {
		t.Fatalf("pty.Start wrapper: %v", err)
	}
	h := &holdPTY{t: t, master: master, cmd: cmd, sock: sock}
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := master.Read(b)
			if n > 0 {
				h.mu.Lock()
				h.buf.Write(b[:n])
				h.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = master.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	h.waitFor("READY", 10*time.Second)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("control socket %s never appeared; output:\n%s", sock, h.output())
		}
		time.Sleep(20 * time.Millisecond)
	}
	return h
}

func (h *holdPTY) output() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.buf.String()
}

func (h *holdPTY) waitFor(want string, timeout time.Duration) {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(h.output(), want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("timed out waiting for %q; output:\n%s", want, h.output())
}

func (h *holdPTY) typeKeys(keys string) {
	h.t.Helper()
	if _, err := h.master.Write([]byte(keys)); err != nil {
		h.t.Fatalf("type %q: %v", keys, err)
	}
}

func (h *holdPTY) steer(text string) {
	h.t.Helper()
	if err := BrokerSay(h.sock, text); err != nil {
		h.t.Fatalf("BrokerSay %q: %v", text, err)
	}
}

func (h *holdPTY) assertNoGOT(timeout time.Duration, forbidden ...string) {
	h.t.Helper()
	time.Sleep(timeout)
	out := h.output()
	for _, f := range forbidden {
		if strings.Contains(out, f) {
			h.t.Fatalf("output contains forbidden %q; output:\n%s", f, out)
		}
	}
}

// A steer between lines is delivered as its own line; a steer mid-line
// waits, never joins, and never submits the person's text — including the
// delayed second Enter.
func TestPTYSteerHeldWhilePersonTypes(t *testing.T) {
	h := startHoldPTYEnv(t, "AGENTPTY_HOLD_HAS=1")

	// Between lines: delivered promptly as its own submission.
	h.steer("BETWEEN")
	h.waitFor(`GOT:"BETWEEN"`, 5*time.Second)
	time.Sleep(1200 * time.Millisecond) // let its second Enter fire harmlessly

	// Mid-line: the steer must wait and must not join or submit.
	h.typeKeys("please run ")
	h.waitFor(`HAS:"please run "`, 20*time.Second) // typed, not still on its way
	h.steer("STEER")
	h.assertNoGOT(600*time.Millisecond, "STEER", `GOT:"please run`)
	h.typeKeys("\r")
	h.waitFor(`GOT:"please run "`, 5*time.Second)
	h.waitFor(`GOT:"STEER"`, 5*time.Second)
	if out := h.output(); strings.Index(out, `GOT:"please run "`) > strings.Index(out, `GOT:"STEER"`) {
		t.Fatalf("person's line must submit before the held steer; output:\n%s", out)
	}
	time.Sleep(1200 * time.Millisecond)

	// Person starts typing inside the second-Enter window: that Enter must
	// never submit their new line.
	h.steer("AGAIN")
	h.waitFor(`GOT:"AGAIN"`, 5*time.Second)
	h.typeKeys("next line")
	h.waitFor(`HAS:"next line"`, 20*time.Second)
	h.assertNoGOT(1200*time.Millisecond, `GOT:"next line"`)
	h.typeKeys("\x15") // Ctrl-U clears it
	h.waitFor("CLR", 5*time.Second)

	// Abandoned line: a held steer stays queued, then is delivered whole
	// after the person clears the line with Ctrl-U.
	h.typeKeys("draft")
	h.waitFor(`HAS:"draft"`, 20*time.Second)
	h.steer("LATER")
	h.assertNoGOT(700*time.Millisecond, "LATER", `GOT:"draft`)
	h.typeKeys("\x15")
	h.waitFor(`GOT:"LATER"`, 5*time.Second)
}

// The same form hold WITHOUT a dialog guard (weave workers and
// held-open chat sessions run steerable with no Dialogs): the session
// still watches its own screen for an open form, so an injected
// message never answers the question for the person (mb evidence,
// 2026-12-23, story d1d24fe22ca5).
func TestPTYSteerHeldWhileQuestionFormOpenNoDialogGuard(t *testing.T) {
	h := startHoldPTYEnv(t, "AGENTPTY_HOLD_FORM=1")
	h.steer("NOTICE")
	h.assertNoGOT(700*time.Millisecond, "ANSWERED", "NOTICE")
	h.typeKeys("\r") // the person answers the form themselves
	h.waitFor(`ANSWERED:""`, 5*time.Second)
	h.waitFor(`GOT:"NOTICE"`, 5*time.Second)
}

// Terminal replies are not a half-typed line (story b80b38a59fde):
// the child asks for its background colour, the terminal (this test,
// on the outer PTY) answers, and a steer is still delivered promptly
// as its own line instead of being held forever.
func TestPTYSteerDeliveredAfterTerminalReply(t *testing.T) {
	h := startHoldPTYEnv(t, "AGENTPTY_HOLD_QUERY=1")
	h.waitFor("QUERYSENT", 5*time.Second)
	h.typeKeys("\x1b]11;rgb:0000/0000/0000\x07") // the terminal answers
	h.steer("DELIVERED")
	h.waitFor(`GOT:"DELIVERED"`, 5*time.Second)
}

// An open question form holds injected text even though the person has
// typed nothing: its Enter would answer the question for them. The
// person answers it themselves; only then is the steer delivered.
func TestPTYSteerHeldWhileQuestionFormOpen(t *testing.T) {
	h := startHoldPTYEnv(t, "AGENTPTY_HOLD_DIALOGS=1", "AGENTPTY_HOLD_FORM=1")
	h.steer("NOTICE")
	h.assertNoGOT(700*time.Millisecond, "ANSWERED", "NOTICE")
	h.typeKeys("\r") // the person answers the form themselves
	h.waitFor(`ANSWERED:""`, 5*time.Second)
	h.waitFor(`GOT:"NOTICE"`, 5*time.Second)
}
