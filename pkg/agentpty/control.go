// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package agentpty

// The pty-agnostic half of Run: the control-line protocol (what `chat steer`
// / `weave say` write at the agent), the output taps, and the terminal size.
// Shared by the unix (creack/pty) and Windows (ConPTY) backends, so the way a
// steer is typed at a TUI cannot drift between them.

import (
	"bufio"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/term"
)

// A managed opening turn includes the agent's pending unified inbox. That can
// legitimately exceed bufio.Scanner's 64 KiB default even though each authored
// message is individually bounded. Keep the line protocol bounded, but size it
// for a real accumulated inbox rather than silently closing the socket halfway
// through the frame (which surfaces to the sender as EPIPE).
const maxPTYControlFrameBytes = 4 << 20

func newPTYControlScanner(r io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxPTYControlFrameBytes)
	return sc
}

// steerEnterDelay separates the typed text from the Enter that submits it.
//
// It is not a magic sleep — it is the difference between typing and pasting.
var steerEnterDelay = 150 * time.Millisecond

// steerResubmitDelay is when the SECOND Enter goes in.
//
// Some TUIs drop an Enter that arrives while they are busy with a turn: the
// steer sits typed but unsent in the input box until the turn ends, which for a
// mid-turn STOP is after the work it was meant to stop. Measured 2026-09-28 on
// agent-bench l4/t3-stop: Muse Code 1.3 0/3 and agy 1.2.12 0 with one Enter; the
// same steer with another Enter 3 s later stopped Muse after the current module
// (2 points). A bare Enter on an empty input box is a no-op in every fleet TUI,
// so the second Enter is harmless when the first one was taken.
var steerResubmitDelay = 3 * time.Second

// isVerbatimFrame reports whether a control line carries exact key
// bytes (chat interrupt, explicit Enter, approval keys) rather than text
// to type. Verbatim frames are never held behind the person's line.
func isVerbatimFrame(line string) bool {
	return strings.HasPrefix(line, "\x00R") || strings.HasPrefix(line, "\x00F")
}

func writePTYControlLine(ptmx io.Writer, line string) error {
	return writePTYControlLineHeld(ptmx, line, nil)
}

// writePTYControlLineHeld is writePTYControlLine with the person's line
// state: no Enter it sends — first or second — may fire while the person
// has an unfinished line, because that Enter would submit their text.
func writePTYControlLineHeld(ptmx io.Writer, line string, typing *typingState) error {
	if line == "" {
		return nil
	}
	// Verbatim frame: \x00R<base64> (or forced \x00F<base64>) — decoded bytes
	// written to PTY exactly as-is (no trailing \r).
	if strings.HasPrefix(line, "\x00R") || strings.HasPrefix(line, "\x00F") {
		decoded, err := base64.StdEncoding.DecodeString(line[2:])
		if err != nil {
			return err
		}
		_, err = ptmx.Write(decoded)
		return err
	}

	// Text first, THEN Enter, as two writes with a pause between them.
	//
	// Sending `text + "\r"` in one write looks like a PASTE, not typing — and a
	// TUI in bracketed-paste mode (codex turns it on, along with the kitty
	// keyboard protocol) puts the pasted text in its input box and does NOT
	// submit it. The steer lands on screen and nothing happens; worse, the echoed
	// text is indistinguishable from an answer to anything reading the output, so
	// the failure looks like a success.
	//
	// That is exactly how `supports_say: false` came to be believed about codex.
	// Two writes, and it submits.
	//
	// And the TEXT itself goes in CHUNKS, because a terminal's input buffer is not
	// infinite. A pty's canonical input queue is ~4096 bytes (MAX_CANON); write a
	// whole conductor brief at it in one go and the tail is simply dropped — no
	// error, no short write, nothing. The agent gets a truncated prompt, or none at
	// all, and sits at an empty input box looking exactly like a model with nothing
	// to say.
	//
	// Measured: a 4 KB opening prompt vanished entirely into an opencode session
	// while a 40-byte probe on the SAME socket went straight through. Every real
	// conductor prompt is 4 KB, so opening a session on any tool that does not take
	// its prompt on argv (opencode, codex) was structurally broken — and it failed
	// as "deepseek did nothing", which is a lie about the model.
	if err := writePTYChunked(ptmx, line); err != nil {
		return err
	}
	time.Sleep(steerEnterDelay)
	if typing.blocked() {
		// The person started typing while this text was landing. Its
		// text is already in their line, but no Enter of ours may
		// submit that line for them.
		return nil
	}
	if _, err := io.WriteString(ptmx, "\r"); err != nil {
		return err
	}
	// Again, for a TUI that dropped the first Enter while busy (see
	// steerResubmitDelay). Synchronous on purpose: frames are written in order,
	// so the next steer's text can never be split by a late Enter.
	time.Sleep(steerResubmitDelay)
	if typing.blocked() {
		// The person began a line inside the resubmit window. A second
		// Enter here would submit their unfinished text (story
		// d1d24fe22ca5, cause 2): skip it.
		return nil
	}
	_, _ = io.WriteString(ptmx, "\r")
	return nil
}

// ptyChunkBytes is comfortably under MAX_CANON (4096) so a chunk can never sit at
// the boundary, and small enough that a TUI's own input handling keeps up.
const ptyChunkBytes = 512

// ptyChunkDelay lets the reader drain between chunks. Without it we simply refill
// the buffer as fast as we overflowed it.
const ptyChunkDelay = 25 * time.Millisecond

// writePTYChunked feeds text to the terminal in pieces, the way typing does.
func writePTYChunked(ptmx io.Writer, s string) error {
	b := []byte(s)
	for len(b) > 0 {
		n := min(ptyChunkBytes, len(b))
		// Do not split a multi-byte rune across a chunk: a terminal handed half a
		// UTF-8 sequence renders garbage and may drop the rest of the line.
		for n < len(b) && n > 0 && b[n]&0xC0 == 0x80 {
			n--
		}
		if n == 0 {
			n = min(ptyChunkBytes, len(b))
		}
		if _, err := ptmx.Write(b[:n]); err != nil {
			return err
		}
		b = b[n:]
		if len(b) > 0 {
			time.Sleep(ptyChunkDelay)
		}
	}
	return nil
}

func tailPTYControlFile(path string, send func(string) error) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	r := bufio.NewReader(f)
	for {
		line, err := r.ReadString('\n')
		if line != "" {
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			_ = send(line)
		}
		if err == nil {
			continue
		}
		if errors.Is(err, io.EOF) {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		return
	}
}

// activityTap wraps an io.Writer and calls bump(n) on each write,
// so the watchdog goroutine can detect a stalled subagent. The
// goroutine uses sync/atomic on the timestamp; the writer itself
// stays lock-free.
type activityTap struct {
	w    io.Writer
	bump func(int)
}

// trustClearTap watches the live output and clears a trust prompt the moment it
// appears — the difference between an agent that attends and one that sits at a
// question nobody is there to answer.
//
// Only GateTrust is routed here. The other gates need a browser or a human, and
// those routes belong to the caller, which knows where an escalation should go.
//
// It answers a STARTUP dialog and nothing else. It used to classify its whole
// 8 KB tail on every write for the life of the session, so any output that
// QUOTED a trust dialog — a diff of gate.go, a story, a log — typed "1" at a
// working agent. In codex that "1" can land in the permissions menu, where 1 is
// Read Only: sprint #328 lost its conductor twice that way, to "cannot open
// queue.lock". So the tap is done after one answer, done once the session has
// been typed at (input), and reads only the end of the screen until then.
type trustClearTap struct {
	w        io.Writer
	deps     RouteDeps
	tail     string
	onRouted func(GateVerdict, string)
	input    *atomic.Bool // set by inputTap; nil means nobody types at this session
	done     bool
}

// inputTap wraps the PTY as the control channel writes to it, and records that
// the session has been typed at — which is what ends the trust tap's watch.
type inputTap struct {
	w     io.Writer
	typed *atomic.Bool
}

func (i *inputTap) Write(p []byte) (int, error) {
	i.typed.Store(true)
	return i.w.Write(p)
}

func newTrustClearTap(w io.Writer, ctlSock string, input *atomic.Bool, onRouted func(GateVerdict, string)) io.Writer {
	return &trustClearTap{
		w:        w,
		input:    input,
		onRouted: onRouted,
		deps: RouteDeps{
			State: &GateRouteState{},
			Say: func(payload string) error {
				return BrokerSay(ctlSock, payload)
			},
		},
	}
}

func (t *trustClearTap) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	if len(p) == 0 || t.done {
		return n, err
	}
	if t.input != nil && t.input.Load() {
		t.done, t.tail = true, ""
		return n, err
	}
	t.tail += string(p)
	if len(t.tail) > 8192 {
		t.tail = t.tail[len(t.tail)-8192:]
	}
	if verdict := ClassifyGate(screenEnd(t.tail, trustDialogLines)); verdict.Kind == GateTrust {
		t.done, t.tail = true, ""
		if action, err := RouteGate(verdict, t.deps); err == nil && action == "say_trust" && t.onRouted != nil {
			t.onRouted(verdict, action)
		}
	}
	return n, err
}

func (a *activityTap) Write(p []byte) (int, error) {
	n, err := a.w.Write(p)
	a.bump(n)
	return n, err
}

// ptySize returns the controlling terminal's size, or 24x80 as
// a fallback so backgrounded subagents still get a sensible default.
func ptySize() (uint16, uint16) {
	if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
		return uint16(h), uint16(w)
	}
	return 24, 80
}
