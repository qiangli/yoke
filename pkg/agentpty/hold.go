package agentpty

// The person's line is never interrupted (story d1d24fe22ca5).
//
// One shared tracker, used by both PTY backends: the person's own key
// stream is observed to learn whether a line is unfinished, and injected
// text waits while it is. The other way round, keys pressed while an
// injected text is being written wait until its Enter, a fraction of a
// second and never more than keyHoldCap, and then pass on unchanged. A held message is
// delivered whole, in sender order, after the person submits or clears
// the line; past the bound the caller is told it is held and the message
// stays queued, so an abandoned line blocks nothing forever and loses
// nothing. Verbatim key frames (chat interrupt ESC, explicit Enter,
// approval keys) are not text and are never held.

import (
	"errors"
	"io"
	"sync"
	"time"
	"unicode/utf8"
)

// ErrHeldTyping is returned to a sender whose message is still queued
// after steerHoldBound because the person has an unfinished line. The
// message stays queued and is delivered when the line is submitted or
// cleared.
var ErrHeldTyping = errors.New("held, the person is typing")

// steerHoldBound bounds how long one sender waits for delivery before it
// is told the message is held. Delivery itself is not bounded by it: the
// queued message is delivered when the person's line finishes.
var steerHoldBound = 30 * time.Second

// keyHoldCap bounds how long the person's keys may wait for an injected
// text. If the write hangs or takes longer, the keys go through anyway.
var keyHoldCap = time.Second

// errInterruptedText reports a text that stopped part-way because the
// person's keys went through at keyHoldCap.
var errInterruptedText = errors.New("text stopped part-way: writing it took too long and the person is typing; wait for their line to finish, then send it again")

type heldControlLine struct {
	deliver func() error
	done    chan struct{}
	err     error
}

// typingState tracks the person's unfinished line and the queue of held
// injected text. The zero value is not usable; use newTypingState.
type typingState struct {
	mu      sync.Mutex
	line    []byte // current unfinished line, as typed bytes
	form    bool   // an open question form/menu the person is answering
	paste   bool   // inside a bracketed paste
	esc     int    // 0 plain, 1 after ESC, 2 inside a CSI sequence
	csi     []byte // CSI parameter bytes collected so far
	queue   []*heldControlLine
	pumping bool
	active  bool          // a delivery is in flight
	keys    bool          // the person's keys are on their way to the terminal
	hold    chan struct{} // open while injected text holds the person's keys
	holdEnd time.Time     // when the keys go through even if hold is open
	serial  sync.Mutex
}

// blocked reports whether injected text must wait: the person has an
// unfinished line, or a question form/menu is open — where they may
// have typed nothing, but an injected Enter would select an option and
// answer the question for them.
func (s *typingState) blocked() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.line) > 0 || s.form
}

// beginText claims the terminal for injected bytes: from here until end
// is called (or keyHoldCap passes) the person's keys wait. It refuses
// when the person has a line, a form, or keys on their way.
func (s *typingState) beginText() (end func(), ok bool) {
	if s == nil {
		return func() {}, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.line) > 0 || s.form || s.keys {
		return func() {}, false
	}
	hold := make(chan struct{})
	s.hold, s.holdEnd = hold, time.Now().Add(keyHoldCap)
	return sync.OnceFunc(func() {
		s.mu.Lock()
		if s.hold == hold {
			s.hold = nil
		}
		s.mu.Unlock()
		close(hold)
	}), true
}

// passKeys writes one chunk of the person's keys whole, after any
// injected text that is being written. The keys count as typing from the
// moment they pass, so a later Enter of ours sees their line.
func (s *typingState) passKeys(dst io.Writer, p []byte) (int, error) {
	if s == nil {
		return dst.Write(p)
	}
	s.mu.Lock()
	for s.hold != nil {
		wait := time.Until(s.holdEnd)
		if wait <= 0 {
			break
		}
		hold := s.hold
		s.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-hold:
		case <-timer.C:
		}
		timer.Stop()
		s.mu.Lock()
	}
	for _, b := range p {
		s.feedByte(b)
	}
	s.keys = true
	s.mu.Unlock()
	n, err := dst.Write(p)
	s.mu.Lock()
	s.keys = false
	waiting := len(s.queue) > 0 && len(s.line) == 0
	s.mu.Unlock()
	if waiting {
		s.kick() // after the person's keys land, never ahead of them
	}
	return n, err
}

// setForm records whether a question form/menu is open on screen. It is
// fed from the dialog guard's screen observation; when a form closes,
// queued messages are kicked toward delivery.
func (s *typingState) setForm(open bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	was := s.form
	s.form = open
	s.mu.Unlock()
	if was && !open {
		s.kick()
	}
}

func newTypingState() *typingState { return &typingState{} }

// unfinished reports whether the person has an unsubmitted line.
func (s *typingState) unfinished() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.line) > 0
}

func (s *typingState) clearLineLocked() {
	s.line = s.line[:0]
}

// feed observes the person's key bytes. It never blocks beyond the mutex
// and never delays the keys themselves; callers write them on untouched.
func (s *typingState) feed(p []byte) {
	if s.feedObserved(p) {
		s.kick()
	}
}

// feedObserved feeds key bytes into the line state and reports whether
// they cleared the line. It does NOT release held messages: callers
// that forward the keys to the PTY kick only after the write lands, so
// a held steer can never reach the terminal ahead of the person's own
// Enter that submitted or cleared the line.
func (s *typingState) feedObserved(p []byte) (cleared bool) {
	if s == nil || len(p) == 0 {
		return false
	}
	s.mu.Lock()
	was := len(s.line)
	for _, b := range p {
		s.feedByte(b)
	}
	now := len(s.line)
	s.mu.Unlock()
	return was > 0 && now == 0
}

func (s *typingState) feedByte(b byte) {
	// Escape-sequence states. Terminal replies (OSC/DCS/APC/PM/SOS
	// strings, SS3 keys) arrive on this same stream and are consumed
	// whole, split reads included, so they never count as typing
	// (story b80b38a59fde).
	for {
		switch s.esc {
		case 1: // after ESC
			s.esc = 0
			switch b {
			case '[':
				s.esc = 2
				s.csi = s.csi[:0]
				return
			case ']', 'P', '_', '^', 'X': // OSC, DCS, APC, PM, SOS
				s.esc = 3
				return
			case 'O': // SS3: exactly one more byte
				s.esc = 5
				return
			}
			// Not a sequence starter: the byte is the person's own
			// typing after a lone ESC key. Count it, below.
		case 3: // inside a string, ends at BEL or ST (ESC \)
			switch b {
			case 0x07:
				s.esc = 0
			case 0x1b:
				s.esc = 4
			case '\r', '\n', 0x03:
				// A person's Enter or Ctrl-C ends the string too and
				// acts as it does in plain text: terminal replies
				// never contain CR, so this only fires for a person
				// who pressed an Alt-] style key and kept typing —
				// their line must stay tracked (b80b38a59fde review).
				s.esc = 0
				s.clearLineLocked()
			}
			return
		case 4: // ESC inside a string: ST ends it, anything else aborts
			switch b {
			case '\\':
				s.esc = 0
				return
			case '\r', '\n', 0x03:
				s.esc = 0
				s.clearLineLocked()
				return
			}
			s.esc = 1
			continue
		case 5: // SS3 final byte
			s.esc = 0
			return
		}
		break
	}
	switch s.esc {
	case 2: // inside CSI, ends at a final byte 0x40-0x7e
		if b >= 0x40 && b <= 0x7e {
			if b == '~' {
				switch string(s.csi) {
				case "200":
					s.paste = true
				case "201":
					s.paste = false
				}
			}
			s.esc = 0
			s.csi = s.csi[:0]
		} else {
			s.csi = append(s.csi, b)
		}
		return
	}
	if b == 0x1b {
		s.esc = 1
		return
	}
	if s.paste {
		// Inside a paste nothing submits; content (including its
		// newlines) leaves the composer non-empty.
		s.line = append(s.line, b)
		return
	}
	switch b {
	case '\r', '\n': // submitted
		s.clearLineLocked()
	case 0x03, 0x15: // Ctrl-C, Ctrl-U: line cleared
		s.clearLineLocked()
	case 0x7f, 0x08: // backspace
		if len(s.line) > 0 {
			_, size := utf8.DecodeLastRune(s.line)
			if size <= 0 {
				size = 1
			}
			s.line = s.line[:len(s.line)-size]
		}
	default:
		if b >= 0x20 || b == '\t' {
			s.line = append(s.line, b)
		}
	}
}

// submitControl delivers injected text now when the person's line is
// empty and nothing is queued; otherwise it queues the message in order
// and waits up to steerHoldBound for the pump to deliver it. On timeout
// it returns ErrHeldTyping and the message stays queued. A delivery
// aborted before its first byte (errHeldBeforeWrite — the person
// started typing after the fast path was chosen) is queued the same
// way, so its text can never join the person's line.
func (s *typingState) submitControl(deliver func() error) error {
	if s == nil {
		return deliver()
	}
	s.mu.Lock()
	if len(s.line) == 0 && !s.form && len(s.queue) == 0 && !s.active {
		s.active = true
		s.mu.Unlock()
		s.serial.Lock()
		err := deliver()
		s.serial.Unlock()
		s.mu.Lock()
		s.active = false
		s.mu.Unlock()
		if errors.Is(err, errHeldBeforeWrite) {
			return s.enqueueAndWait(deliver)
		}
		s.kick()
		return err
	}
	s.mu.Unlock()
	return s.enqueueAndWait(deliver)
}

// enqueueAndWait queues one message in sender order and waits up to
// steerHoldBound for the pump to deliver it.
func (s *typingState) enqueueAndWait(deliver func() error) error {
	e := &heldControlLine{deliver: deliver, done: make(chan struct{})}
	s.mu.Lock()
	s.queue = append(s.queue, e)
	s.mu.Unlock()
	s.kick()
	timer := time.NewTimer(steerHoldBound)
	defer timer.Stop()
	select {
	case <-e.done:
		return e.err
	case <-timer.C:
		return ErrHeldTyping
	}
}

func (s *typingState) kick() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.pumping {
		s.mu.Unlock()
		return
	}
	s.pumping = true
	s.mu.Unlock()
	go s.pump()
}

// pump delivers queued messages in order whenever the person's line is
// empty. It runs off the person's key path, so their keys never wait.
func (s *typingState) pump() {
	for {
		s.mu.Lock()
		if len(s.queue) == 0 || len(s.line) > 0 || s.form || s.active || s.keys {
			s.pumping = false
			s.mu.Unlock()
			return
		}
		e := s.queue[0]
		s.queue = s.queue[1:]
		s.active = true
		s.mu.Unlock()

		s.serial.Lock()
		err := e.deliver()
		s.serial.Unlock()

		if errors.Is(err, errHeldBeforeWrite) {
			// The person started typing after this message reached
			// the head of the queue. Nothing was written; put it
			// back at the head; the check above decides whether to wait
			// for the line to clear or whether it already has.
			s.mu.Lock()
			s.queue = append([]*heldControlLine{e}, s.queue...)
			s.active = false
			s.mu.Unlock()
			continue
		}

		s.mu.Lock()
		e.err = err
		s.active = false
		s.mu.Unlock()
		close(e.done)
	}
}

// writeKeys delivers one keyboard controller's raw keys: they feed the
// same line state as the local person's keys (so injected text waits
// behind the controller's half-typed line or open form), then reach the
// terminal exactly as typed. The shared serial lock keeps a controller
// chunk from splitting a steer delivery already in flight, and vice
// versa.
func (s *typingState) writeKeys(w io.Writer, p []byte) error {
	if s == nil {
		_, err := w.Write(p)
		return err
	}
	s.serial.Lock()
	cleared := s.feedObserved(p)
	_, err := w.Write(p)
	s.serial.Unlock()
	if cleared {
		s.kick() // after the keys land, never ahead of them
	}
	return err
}

// copyPersonInput forwards the person's keys to the PTY, observing them
// for the shared line state. Keys wait only while injected text is being
// written (see passKeys).
func copyPersonInput(dst io.Writer, src io.Reader, typing *typingState) (int64, error) {
	return copyPersonInputNotify(dst, src, typing, nil)
}

// copyPersonInputNotify is copyPersonInput with a hook run after each
// local key chunk lands — the keyboard arbiter's local-reclaim trigger:
// a person typing at the session's own keyboard takes control back.
func copyPersonInputNotify(dst io.Writer, src io.Reader, typing *typingState, notify func()) (int64, error) {
	buf := make([]byte, 4096)
	var total int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			wn, werr := typing.passKeys(dst, buf[:n])
			total += int64(wn)
			if notify != nil {
				notify()
			}
			if werr != nil {
				return total, werr
			}
			if wn != n {
				return total, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				return total, nil
			}
			return total, rerr
		}
	}
}
