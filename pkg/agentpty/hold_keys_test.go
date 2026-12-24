package agentpty

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// termLog is a terminal that records each write; onWrite may block or
// fail a write before it is recorded.
type termLog struct {
	mu      sync.Mutex
	writes  []string
	onWrite func(string) error
}

func (l *termLog) Write(p []byte) (int, error) {
	if l.onWrite != nil {
		if err := l.onWrite(string(p)); err != nil {
			return 0, err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.writes = append(l.writes, string(p))
	return len(p), nil
}

func (l *termLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.writes, "")
}

func (l *termLog) waitFor(t *testing.T, want string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if strings.Contains(l.String(), want) {
			return
		}
	}
	t.Fatalf("terminal never got %q; got %q", want, l.String())
}

// person connects a keyboard to the terminal and returns its keys.
func person(t *testing.T, term io.Writer, typing *typingState) func(string) {
	r, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	go func() { _, _ = copyPersonInput(term, r, typing) }()
	return func(keys string) { _, _ = io.WriteString(w, keys) }
}

func holdDelays(t *testing.T, enter, resubmit, limit time.Duration) {
	oldEnter, oldResubmit, oldCap := steerEnterDelay, steerResubmitDelay, keyHoldCap
	steerEnterDelay, steerResubmitDelay, keyHoldCap = enter, resubmit, limit
	t.Cleanup(func() { steerEnterDelay, steerResubmitDelay, keyHoldCap = oldEnter, oldResubmit, oldCap })
}

// Keys pressed while an injected text is on its way wait for its Enter:
// the text is submitted alone, the person's words follow whole and once,
// and the second Enter leaves them alone.
func TestPersonKeysNeverJoinInjectedText(t *testing.T) {
	holdDelays(t, steerEnterDelay, 300*time.Millisecond, 20*time.Second)
	t.Run("cases", func(t *testing.T) {
		for _, after := range []int{20, 60, 120} {
			for _, size := range []int{5, 4000} {
				t.Run(fmt.Sprintf("%dms_%dB", after, size), func(t *testing.T) {
					t.Parallel()
					text := strings.Repeat("S", size)
					term, typing := &termLog{}, newTypingState()
					keys := person(t, term, typing)
					sent := make(chan error, 1)
					go func() {
						sent <- typing.submitControl(func() error { return writePTYControlLineHeld(term, text, typing) })
					}()
					term.waitFor(t, "S")
					time.Sleep(time.Duration(after) * time.Millisecond)
					keys("my own ")
					keys("words")
					if err := <-sent; err != nil {
						t.Fatal(err)
					}
					term.waitFor(t, "words")
					// Slow machines may start the keys after our Enters; the
					// second Enter then landed on an empty line.
					got := strings.Replace(term.String(), "\r\r", "\r", 1)
					if got != text+"\rmy own words" {
						t.Fatalf("terminal got %q", got)
					}
				})
			}
		}
	})
}

// Ctrl-C, a paste, arrow keys and multi-byte text wait their turn and
// arrive as the same bytes, in one piece each.
func TestPersonKeysPassWholeAfterInjectedText(t *testing.T) {
	holdDelays(t, 200*time.Millisecond, time.Millisecond, 20*time.Second)
	for _, k := range []string{"\x03", "\x1b[200~one\rtwo é\x1b[201~", "\x1b[A", "日本語"} {
		term, typing := &termLog{}, newTypingState()
		keys := person(t, term, typing)
		sent := make(chan error, 1)
		go func() { sent <- writePTYControlLineHeld(term, "STEER", typing) }()
		term.waitFor(t, "STEER")
		keys(k)
		term.waitFor(t, k)
		if err := <-sent; err != nil {
			t.Fatal(err)
		}
		term.mu.Lock()
		writes := append([]string(nil), term.writes...)
		term.mu.Unlock()
		if len(writes) < 3 || writes[0] != "STEER" || writes[1] != "\r" || strings.Count(strings.Join(writes, ""), k) != 1 {
			t.Fatalf("writes = %q, want the text, its Enter, then the keys once", writes)
		}
		whole := false
		for _, w := range writes {
			whole = whole || w == k
		}
		if !whole {
			t.Fatalf("writes = %q, want %q in one piece", writes, k)
		}
	}
}

// A write that hangs holds the keys no longer than the cap, and what is
// left of the text then stays out of the person's line.
func TestPersonKeysPassWhenInjectedTextHangs(t *testing.T) {
	holdDelays(t, time.Millisecond, time.Millisecond, 100*time.Millisecond)
	for _, k := range []string{"hello", "\x03"} {
		hung := make(chan struct{})
		term := &termLog{onWrite: func(p string) error {
			if strings.HasPrefix(p, "S") {
				<-hung
			}
			return nil
		}}
		typing := newTypingState()
		keys := person(t, term, typing)
		sent := make(chan error, 1)
		go func() { sent <- writePTYControlLineHeld(term, strings.Repeat("S", 4000), typing) }()
		for !typing.holdsKeys() {
			time.Sleep(time.Millisecond)
		}
		keys(k)
		term.waitFor(t, k) // while the text is still hanging
		close(hung)
		err := <-sent
		if k == "\x03" {
			continue // an empty line: the text may go on
		}
		if !errors.Is(err, errInterruptedText) {
			t.Fatalf("err = %v, want errInterruptedText", err)
		}
		if got := term.String(); strings.Contains(got, "\r") || len(got) != len(k)+ptyChunkBytes {
			t.Fatalf("after the keys went through the terminal got %q", got)
		}
	}
}

// A failed write gives the keyboard back at once, not at the cap.
func TestPersonKeysPassWhenInjectedTextFails(t *testing.T) {
	holdDelays(t, time.Millisecond, time.Millisecond, time.Hour)
	broken := errors.New("terminal gone")
	term := &termLog{onWrite: func(p string) error {
		if strings.HasPrefix(p, "S") {
			return broken
		}
		return nil
	}}
	typing := newTypingState()
	if err := writePTYControlLineHeld(term, "STEER", typing); !errors.Is(err, broken) {
		t.Fatalf("err = %v, want the write error", err)
	}
	var out bytes.Buffer
	if _, err := copyPersonInput(&out, strings.NewReader("hello"), typing); err != nil || out.String() != "hello" {
		t.Fatalf("keys after a failed send = %q, %v", out.String(), err)
	}
}

// holdsKeys reports whether injected text holds the keys right now.
func (s *typingState) holdsKeys() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hold != nil
}
