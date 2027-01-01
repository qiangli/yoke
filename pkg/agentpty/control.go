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
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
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

// errHeldBeforeWrite aborts a steer delivery before any byte is
// written because the person's line (or an open form) makes injected
// text unsafe right now. The typing queue requeues the message and
// delivers it when the line clears; nothing was typed, so no text can
// join or submit the person's line.
var errHeldBeforeWrite = errors.New("held before write: the person is typing")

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
	if isVerifiedEnterFrame(line) {
		return fmt.Errorf("%w: verified Enter requires DialogGuard screen check", ErrEnterUnverified)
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

	// Hold enforced at write time, not only at decision time: the
	// person may have started typing since this delivery was chosen.
	// Writing now would land our text inside their line (and a later
	// Enter could submit it), so abort before the first byte and let
	// the queue deliver the message whole when the line clears. From the
	// first byte to our Enter the person's keys wait in turn, so what they
	// start now cannot land inside our text either.
	release, ok := typing.beginText()
	if !ok {
		return errHeldBeforeWrite
	}
	defer release()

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
	if err := writePTYChunkedUntil(ptmx, line, typing.unfinished); err != nil {
		return err
	}
	time.Sleep(steerEnterDelay)
	if typing.blocked() {
		// A form opened, or the write took longer than keyHoldCap and the
		// person's keys went through. No Enter of ours may answer that
		// form or submit that line for them.
		return nil
	}
	if _, err := io.WriteString(ptmx, "\r"); err != nil {
		return err
	}
	release()
	// Again, for a TUI that dropped the first Enter while busy (see
	// steerResubmitDelay). Synchronous on purpose: frames are written in order,
	// so the next steer's text can never be split by a late Enter.
	time.Sleep(steerResubmitDelay)
	again, ok := typing.beginText()
	if !ok {
		// The person began a line inside the resubmit window. A second
		// Enter here would submit their unfinished text (story
		// d1d24fe22ca5, cause 2): skip it.
		return nil
	}
	defer again()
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
	return writePTYChunkedUntil(ptmx, s, func() bool { return false })
}

// writePTYChunkedUntil stops between chunks once stop reports true.
func writePTYChunkedUntil(ptmx io.Writer, s string, stop func() bool) error {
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
			if stop() {
				return errInterruptedText
			}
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
			if isVerifiedEnterFrame(line) {
				continue
			}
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

// --- One keyboard controller (story 43eec872b99f) ---
//
// The control channel already carries two frame kinds: prose to type
// (a steer) and verbatim key bytes (\x00R/\x00F: interrupt, explicit
// Enter, approval keys). Keyboard control adds three more on the SAME
// channel — no new socket, service or dependency:
//
//	\x00C acquire <holder>   ask for the keyboard (answered on the conn)
//	\x00C release            give the keyboard back
//	\x00K<base64>            raw key bytes from the current controller
//
// One controller at a time. A second acquire is refused with the
// holder's name. The session's own (local) keyboard takes control back
// just by typing. Control ends on release, disconnect or loss of the
// client; keys still in flight are dropped. None of this touches the
// child process, its size, or the watchdogs.

// KeyboardAcquireFrame asks for exclusive keyboard control as holder.
func KeyboardAcquireFrame(holder string) string {
	return "\x00C acquire " + sanitizeHolder(holder) + "\n"
}

// KeyboardReleaseFrame gives keyboard control back.
func KeyboardReleaseFrame() string { return "\x00C release\n" }

// KeyboardKeysFrame carries raw key bytes from the keyboard controller,
// exactly as typed.
func KeyboardKeysFrame(p []byte) string {
	return "\x00K" + base64.StdEncoding.EncodeToString(p) + "\n"
}

func sanitizeHolder(holder string) string {
	holder = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, holder)
	holder = strings.Join(strings.Fields(holder), " ")
	if holder == "" {
		holder = "unknown"
	}
	return holder
}

// isKeyboardFrame reports whether a control line belongs to the
// keyboard-control protocol rather than the steer protocol.
func isKeyboardFrame(line string) bool {
	return strings.HasPrefix(line, "\x00C ") || strings.HasPrefix(line, "\x00K")
}

func parseKeyboardAcquire(line string) (string, bool) {
	const p = "\x00C acquire "
	if !strings.HasPrefix(line, p) {
		return "", false
	}
	h := strings.TrimSpace(line[len(p):])
	return h, h != ""
}

func isKeyboardRelease(line string) bool { return line == "\x00C release" }

func parseKeyboardKeys(line string) ([]byte, bool) {
	if !strings.HasPrefix(line, "\x00K") {
		return nil, false
	}
	b, err := base64.StdEncoding.DecodeString(line[len("\x00K"):])
	if err != nil {
		return nil, false
	}
	return b, true
}

// keyboardControl arbitrates the one keyboard controller. The zero
// value is not usable; use newKeyboardControl.
type keyboardControl struct {
	mu     sync.Mutex
	holder string
	conn   uint64
}

func newKeyboardControl() *keyboardControl { return &keyboardControl{} }

// acquire grants the keyboard to conn, or reports who already holds it.
func (k *keyboardControl) acquire(conn uint64, holder string) (heldBy string, ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.holder != "" && k.conn != conn {
		return k.holder, false
	}
	k.holder, k.conn = holder, conn
	return "", true
}

// release frees the keyboard when conn holds it; a non-holder's release
// changes nothing.
func (k *keyboardControl) release(conn uint64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.conn == conn {
		k.holder, k.conn = "", 0
	}
}

// dropConn frees the keyboard when the holding connection is gone
// (release, disconnect or loss of the client are the same event here).
func (k *keyboardControl) dropConn(conn uint64) { k.release(conn) }

// reclaimLocal takes the keyboard back for the session's own keyboard.
// It reports the evicted connection, if any, so the server can tell
// that client it lost control.
func (k *keyboardControl) reclaimLocal() (evicted uint64, held bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.holder == "" {
		return 0, false
	}
	evicted, k.holder, k.conn = k.conn, "", 0
	return evicted, true
}

func (k *keyboardControl) isHolder(conn uint64) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.holder != "" && k.conn == conn
}

// controlServer serves one control listener: steer lines keep their
// existing one-way handling, keyboard frames are arbitrated, and only
// the acquire handshake is answered on the connection.
type controlServer struct {
	typing *typingState
	kb     *keyboardControl
	keys   io.Writer
	raw    func() bool // nil = false (canonical / unknown)
	send   func(string) error

	mu    sync.Mutex
	seq   uint64
	conns map[uint64]net.Conn
}

func newControlServer(typing *typingState, keys io.Writer, send func(string) error) *controlServer {
	return &controlServer{typing: typing, kb: newKeyboardControl(), keys: keys, send: send, conns: map[uint64]net.Conn{}}
}

// serveConn handles one accepted control connection until it closes.
func (s *controlServer) serveConn(c net.Conn) {
	s.mu.Lock()
	s.seq++
	id := s.seq
	s.conns[id] = c
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, id)
		s.mu.Unlock()
		s.kb.dropConn(id)
		_ = c.Close()
	}()
	sc := newPTYControlScanner(c)
	for sc.Scan() {
		line := sc.Text()
		if holder, ok := parseKeyboardAcquire(line); ok {
			if heldBy, ok := s.kb.acquire(id, holder); ok {
				_, _ = fmt.Fprintf(c, "OK keyboard %s\n", holder)
				if s.raw != nil && s.raw() {
					// Send via writeKeys so it waits its turn behind any
					// in-flight agent text rather than breaking its hold.
					_ = s.typing.writeKeys(s.keys, []byte{0x0c})
				}
			} else {
				_, _ = fmt.Fprintf(c, "REFUSED keyboard held by %s\n", heldBy)
			}
			continue
		}
		if isKeyboardRelease(line) {
			s.kb.release(id)
			_, _ = fmt.Fprintf(c, "OK released\n")
			continue
		}
		if keys, ok := parseKeyboardKeys(line); ok {
			if s.kb.isHolder(id) {
				_ = s.typing.writeKeys(s.keys, keys)
			}
			continue // keys from anyone else, or after control ended, are dropped
		}
		if isVerifiedEnterFrame(line) {
			if err := s.send(line); err != nil {
				_, _ = fmt.Fprintf(c, "REFUSED %s\n", sanitizeHolder(err.Error()))
			} else {
				_, _ = fmt.Fprintf(c, "OK\n")
			}
			continue
		}
		_ = s.send(line)
	}
}

// localKey records a keypress at the session's own keyboard: control
// passes back to the local person, and the evicted controller is told
// and disconnected so keys it still has in flight go nowhere.
func (s *controlServer) localKey() {
	evicted, held := s.kb.reclaimLocal()
	if !held {
		return
	}
	s.mu.Lock()
	c := s.conns[evicted]
	s.mu.Unlock()
	if c != nil {
		_, _ = fmt.Fprintf(c, "LOST keyboard: the session's own keyboard took control back\n")
		_ = c.Close()
	}
}

// KeyboardHeldError reports a refused keyboard acquire: the named
// holder has the keyboard, and the fix is to ask them for it.
type KeyboardHeldError struct{ HeldBy string }

func (e *KeyboardHeldError) Error() string {
	return fmt.Sprintf("keyboard control is held by %s; ask them to detach (Ctrl-] in `chat attach --control`) or wait for them to release it", e.HeldBy)
}

// KeyboardClient is one held keyboard-control connection.
type KeyboardClient struct {
	mu       sync.Mutex
	conn     net.Conn
	r        *bufio.Reader
	holder   string
	released bool
	watching bool
	done     chan struct{}
}

// DialKeyboard acquires exclusive keyboard control of the session on
// ctlSock as holder. A refused acquire returns *KeyboardHeldError.
// Keyboard control needs the live control socket; the steer file
// fallback cannot carry it.
func DialKeyboard(ctlSock, holder string) (*KeyboardClient, error) {
	if strings.TrimSpace(ctlSock) == "" {
		return nil, fmt.Errorf("control socket unavailable")
	}
	holder = sanitizeHolder(holder)
	conn, err := net.DialTimeout("unix", ctlSock, 3*time.Second)
	if err != nil {
		return nil, fmt.Errorf("keyboard control needs a live control socket: %w", err)
	}
	k := &KeyboardClient{conn: conn, holder: holder, r: bufio.NewReader(conn)}
	if _, err := conn.Write([]byte(KeyboardAcquireFrame(holder))); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("keyboard acquire: %w", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := k.r.ReadString('\n')
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("keyboard acquire: %w", err)
	}
	line = strings.TrimRight(line, "\r\n")
	switch {
	case strings.HasPrefix(line, "OK keyboard"):
		return k, nil
	case strings.HasPrefix(line, "REFUSED keyboard held by "):
		heldBy := strings.TrimPrefix(line, "REFUSED keyboard held by ")
		_ = conn.Close()
		return nil, &KeyboardHeldError{HeldBy: heldBy}
	default:
		_ = conn.Close()
		return nil, fmt.Errorf("keyboard acquire: unexpected reply %q (the session may predate keyboard control; restart it)", line)
	}
}

// WriteKeys sends raw key bytes to the session exactly as typed.
func (k *KeyboardClient) WriteKeys(p []byte) error {
	if k.released {
		return fmt.Errorf("keyboard control already released")
	}
	_, err := k.conn.Write([]byte(KeyboardKeysFrame(p)))
	return err
}

// WriteKeysUntil bounds a write for clients that must also service
// revocation and disconnect events. A timed-out client must close the lease.
func (k *KeyboardClient) WriteKeysUntil(p []byte, deadline time.Time) error {
	if err := k.conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	defer k.conn.SetWriteDeadline(time.Time{})
	return k.WriteKeys(p)
}

// WatchLost delivers the server's loss notice (local reclaim) or the
// close of the connection, whichever comes first.
func (k *KeyboardClient) WatchLost() <-chan string {
	ch := make(chan string, 1)
	k.mu.Lock()
	k.watching = true
	done := make(chan struct{})
	k.done = done
	k.mu.Unlock()
	go func() {
		defer close(done)
		line, _ := k.r.ReadString('\n')
		ch <- strings.TrimRight(line, "\r\n")
	}()
	return ch
}

// releaseAckBound is the safety valve of Release, not its expected wait:
// the acknowledgement is written the moment the server processes the
// frame, so waiting for it is synchronization, not a timeout. Under load
// (the rc.60 comparison run) the server goroutine can need seconds; a
// bound that fires at 2 s let Release report success while control was
// still held. Only a wedged session or host outlives this one, and then
// the error says the release may still be held instead of pretending.
var releaseAckBound = 30 * time.Second

// Release gives the keyboard back and returns only once the server has
// confirmed that control is freed (or the connection ended, which frees
// it by disconnect), so a later acquire cannot be refused.
func (k *KeyboardClient) Release() error {
	k.mu.Lock()
	if k.released {
		k.mu.Unlock()
		return nil
	}
	k.released = true
	watching := k.watching
	done := k.done
	k.mu.Unlock()

	_, err := k.conn.Write([]byte(KeyboardReleaseFrame()))
	if err == nil {
		missed := fmt.Errorf("keyboard release was not confirmed within %s; control may still be held", releaseAckBound)
		if watching && done != nil {
			t := time.NewTimer(releaseAckBound)
			select {
			case <-done:
			case <-t.C:
				err = missed
			}
			t.Stop()
		} else {
			_ = k.conn.SetReadDeadline(time.Now().Add(releaseAckBound))
			_, rerr := k.r.ReadString('\n')
			_ = k.conn.SetReadDeadline(time.Time{})
			var nerr net.Error
			if errors.As(rerr, &nerr) && nerr.Timeout() {
				err = missed
			}
			// Any other read error — the server side is gone —
			// leaves control freed by the disconnect.
		}
	}
	_ = k.conn.Close()
	return err
}

// Close drops the connection without releasing first — the abrupt
// disconnect the server treats as loss of the client.
func (k *KeyboardClient) Close() error {
	k.mu.Lock()
	k.released = true
	k.mu.Unlock()
	return k.conn.Close()
}

// ptySize returns the controlling terminal's size, or 24x80 as
// a fallback so backgrounded subagents still get a sensible default.
func ptySize() (uint16, uint16) {
	if w, h, err := term.GetSize(int(os.Stdout.Fd())); err == nil {
		return uint16(h), uint16(w)
	}
	return 24, 80
}
