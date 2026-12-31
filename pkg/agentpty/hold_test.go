package agentpty

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// The line tracker: typing makes a line unfinished; Enter, Ctrl-C and
// Ctrl-U finish it; backspace can empty it; a paste's newlines do not
// submit it.
func TestTypingStateLineLifecycle(t *testing.T) {
	s := newTypingState()
	if s.unfinished() {
		t.Fatal("fresh state must be finished")
	}
	s.feed([]byte("please run "))
	if !s.unfinished() {
		t.Fatal("typed text must be unfinished")
	}
	s.feed([]byte("\x7f\x7f\x7f\x7f\x7f\x7f\x7f\x7f\x7f\x7f\x7f")) // erase "please run "
	if s.unfinished() {
		t.Fatal("backspacing to empty must finish the line")
	}
	s.feed([]byte("draft"))
	s.feed([]byte("\x15")) // Ctrl-U
	if s.unfinished() {
		t.Fatal("Ctrl-U must finish the line")
	}
	s.feed([]byte("draft"))
	s.feed([]byte("\x03")) // Ctrl-C
	if s.unfinished() {
		t.Fatal("Ctrl-C must finish the line")
	}
	s.feed([]byte("draft"))
	s.feed([]byte("\r"))
	if s.unfinished() {
		t.Fatal("Enter must finish the line")
	}
	// Bracketed paste with several lines: nothing submits mid-paste, and
	// the pasted text leaves the line unfinished until Enter.
	s.feed([]byte("\x1b[200~one\ntwo\rthree\x1b[201~"))
	if !s.unfinished() {
		t.Fatal("pasted text must be unfinished")
	}
	s.feed([]byte("\n"))
	if s.unfinished() {
		t.Fatal("Enter after a paste must finish the line")
	}
	// Escape sequences (arrow keys) do not count as text.
	s.feed([]byte("\x1b[A\x1b[B"))
	if s.unfinished() {
		t.Fatal("arrow keys must not start a line")
	}
}

// Terminal replies are not typing (story b80b38a59fde): a terminal
// answers the program's queries (colour reports, DCS/APC strings, SS3
// keys) on the same input stream, and none of it may count as the
// person's half-typed line — otherwise every steer is held forever
// behind a line nobody typed. Each reply is also fed split at every
// byte, because a read boundary can fall anywhere inside it.
func TestTypingStateTerminalRepliesAreNotTyping(t *testing.T) {
	replies := map[string]string{
		"OSC colour, BEL": "\x1b]11;rgb:0000/0000/0000\x07",
		"OSC colour, ST":  "\x1b]11;rgb:0000/0000/0000\x1b\\",
		"DCS device":      "\x1bP>|Term 1.0\x1b\\",
		"APC kitty":       "\x1b_Gi=1;OK\x1b\\",
		"PM":              "\x1b^note\x1b\\",
		"SOS":             "\x1bXnote\x1b\\",
		"SS3 arrow":       "\x1bOA",
		"CSI attributes":  "\x1b[?62;22c",
		"CSI version":     "\x1b[>0;10;1c",
	}
	for name, reply := range replies {
		for split := 0; split <= len(reply); split++ {
			s := newTypingState()
			s.feed([]byte(reply[:split]))
			s.feed([]byte(reply[split:]))
			if s.unfinished() {
				t.Fatalf("%s split %d: reply counted as typing, line %q", name, split, s.line)
			}
		}
	}
}

// Text typed before and after a terminal reply is still the person's
// line, held exactly as before.
func TestTypingStateReplyBetweenTypedTextStillHeld(t *testing.T) {
	s := newTypingState()
	s.feed([]byte("ab"))
	s.feed([]byte("\x1b]11;rgb:0000/0000/0000\x07"))
	s.feed([]byte("cd"))
	if !s.unfinished() || string(s.line) != "abcd" {
		t.Fatalf("line = %q unfinished=%v, want abcd held", s.line, s.unfinished())
	}
	s.feed([]byte("\r"))
	if s.unfinished() {
		t.Fatal("Enter must still submit the person's line")
	}
}

// A string ended by the person's own Enter or Ctrl-C acts as it does
// in plain text, and typing after it is tracked again: Alt-] or
// Alt-Shift-P must not put the tracker in a string until BEL and
// swallow everything after, Enter included (b80b38a59fde review).
func TestTypingStateStringEndedByEnterThenTypingHeld(t *testing.T) {
	for _, end := range []string{"\r", "\n", "\x03"} {
		s := newTypingState()
		s.feed([]byte("\x1bP")) // Alt-Shift-P opens a DCS string
		s.feed([]byte("x"))     // string content
		s.feed([]byte(end))     // the person's Enter / Ctrl-C ends it
		s.feed([]byte("hello")) // typing after it
		if string(s.line) != "hello" || !s.unfinished() {
			t.Fatalf("end %q: line = %q unfinished=%v, want hello held", end, s.line, s.unfinished())
		}
		osc := newTypingState()
		osc.feed([]byte("\x1b]")) // Alt-] opens an OSC string
		osc.feed([]byte(end))
		osc.feed([]byte("hello"))
		if string(osc.line) != "hello" || !osc.unfinished() {
			t.Fatalf("osc end %q: line = %q, want hello held", end, osc.line)
		}
	}
}

// A lone ESC key followed by typing does not swallow the typing.
func TestTypingStateLoneEscapeThenTyping(t *testing.T) {
	s := newTypingState()
	s.feed([]byte("\x1b"))
	s.feed([]byte("hi"))
	if string(s.line) != "hi" {
		t.Fatalf("line = %q, want hi (ESC must not swallow typing)", s.line)
	}
}

// Held messages are delivered whole, in order, only after the person
// submits; several senders keep their order.
func TestTypingStateHeldDeliveredInOrderAfterSubmit(t *testing.T) {
	old := steerHoldBound
	steerHoldBound = 5 * time.Second
	t.Cleanup(func() { steerHoldBound = old })

	s := newTypingState()
	s.feed([]byte("mine"))
	var mu sync.Mutex
	var delivered []string
	errs := make(chan error, 3)
	for i, msg := range []string{"ONE", "TWO", "THREE"} {
		msg := msg
		go func() {
			errs <- s.submitControl(func() error {
				mu.Lock()
				delivered = append(delivered, msg)
				mu.Unlock()
				return nil
			})
		}()
		// Keep queue order deterministic: wait for this sender to queue.
		deadline := time.Now().Add(2 * time.Second)
		for {
			s.mu.Lock()
			n := len(s.queue)
			s.mu.Unlock()
			if n == i+1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("sender %q never queued", msg)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	mu.Lock()
	if len(delivered) != 0 {
		mu.Unlock()
		t.Fatalf("delivered %v while the person was typing", delivered)
	}
	mu.Unlock()
	s.feed([]byte("\r"))
	for range []string{"ONE", "TWO", "THREE"} {
		if err := <-errs; err != nil {
			t.Fatalf("submitControl: %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(delivered, ",") != "ONE,TWO,THREE" {
		t.Fatalf("delivered %v, want [ONE TWO THREE] in order", delivered)
	}
}

// Past the bound the sender is told the message is held, and the message
// stays queued: it is still delivered when the line is finally cleared.
func TestTypingStateBoundTellsSenderAndKeepsMessage(t *testing.T) {
	old := steerHoldBound
	steerHoldBound = 60 * time.Millisecond
	t.Cleanup(func() { steerHoldBound = old })

	s := newTypingState()
	s.feed([]byte("abandoned draft"))
	delivered := make(chan struct{}, 1)
	err := s.submitControl(func() error { delivered <- struct{}{}; return nil })
	if !errors.Is(err, ErrHeldTyping) {
		t.Fatalf("submitControl err = %v, want ErrHeldTyping", err)
	}
	select {
	case <-delivered:
		t.Fatal("message delivered into an unfinished line")
	case <-time.After(50 * time.Millisecond):
	}
	s.feed([]byte("\x03")) // person abandons the line with Ctrl-C
	select {
	case <-delivered:
	case <-time.After(2 * time.Second):
		t.Fatal("held message not delivered after the line cleared")
	}
}

// The delayed second Enter never fires while the person has a line.
func TestWritePTYControlLineHeldSkipsSecondEnterWhileTyping(t *testing.T) {
	oldEnter, oldResubmit := steerEnterDelay, steerResubmitDelay
	steerEnterDelay, steerResubmitDelay = 10*time.Millisecond, 120*time.Millisecond
	t.Cleanup(func() { steerEnterDelay, steerResubmitDelay = oldEnter, oldResubmit })

	s := newTypingState()
	var w writeLog
	done := make(chan error, 1)
	go func() { done <- writePTYControlLineHeld(&w, "STEER", s) }()
	time.Sleep(50 * time.Millisecond) // first Enter has fired; resubmit pending
	s.feed([]byte("my own words"))
	if err := <-done; err != nil {
		t.Fatalf("writePTYControlLineHeld: %v", err)
	}
	joined := strings.Join(w.writes, "")
	if strings.Count(joined, "\r") != 1 {
		t.Fatalf("writes = %q, want text and exactly one Enter", w.writes)
	}
}

// The hold is enforced at write time too: a delivery chosen while the
// line was empty aborts before its first byte if the person has since
// started typing, so its text can never join the person's line.
func TestWritePTYControlLineHeldAbortsBeforeWriteWhileTyping(t *testing.T) {
	s := newTypingState()
	s.feed([]byte("mine"))
	var w writeLog
	err := writePTYControlLineHeld(&w, "STEER", s)
	if !errors.Is(err, errHeldBeforeWrite) {
		t.Fatalf("err = %v, want errHeldBeforeWrite", err)
	}
	if len(w.writes) != 0 {
		t.Fatalf("writes = %q, want nothing written into the person's line", w.writes)
	}
}

// An aborted delivery is requeued whole and delivered after the person
// clears their line — not dropped, not split.
func TestSubmitControlRequeuesAbortedDelivery(t *testing.T) {
	oldEnter, oldResubmit := steerEnterDelay, steerResubmitDelay
	steerEnterDelay, steerResubmitDelay = time.Millisecond, time.Millisecond
	t.Cleanup(func() { steerEnterDelay, steerResubmitDelay = oldEnter, oldResubmit })
	oldBound := steerHoldBound
	steerHoldBound = 5 * time.Second
	t.Cleanup(func() { steerHoldBound = oldBound })

	s := newTypingState()
	var w writeLog
	fed := false
	deliver := func() error {
		if !fed {
			fed = true
			s.feed([]byte("x")) // the person starts typing as delivery begins
		}
		return writePTYControlLineHeld(&w, "STEER", s)
	}
	done := make(chan error, 1)
	go func() { done <- s.submitControl(deliver) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		n := len(s.queue)
		s.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(w.writes) != 0 {
		t.Fatalf("writes = %q, want the aborted steer fully requeued", w.writes)
	}
	s.feed([]byte("\x15")) // person clears their line
	if err := <-done; err != nil {
		t.Fatalf("submitControl: %v", err)
	}
	if !strings.Contains(strings.Join(w.writes, ""), "STEER") {
		t.Fatalf("writes = %q, want the requeued steer delivered after the line cleared", w.writes)
	}
}

// A verbatim frame (chat interrupt ESC) is a key, not text: it bypasses.
func TestVerbatimFramesBypassHold(t *testing.T) {
	if !isVerbatimFrame(VerbatimFrame([]byte{0x1b})) {
		t.Fatal("ESC verbatim frame must be recognized")
	}
	if isVerbatimFrame("please run the tests") {
		t.Fatal("plain text must not be treated as verbatim")
	}
}

// The person's keys are forwarded immediately and observed, never held.
func TestCopyPersonInputForwardsImmediately(t *testing.T) {
	s := newTypingState()
	var out bytes.Buffer
	n, err := copyPersonInput(&out, strings.NewReader("hello"), s)
	if err != nil || n != 5 || out.String() != "hello" {
		t.Fatalf("copyPersonInput = %d, %v, %q", n, err, out.String())
	}
	if !s.unfinished() {
		t.Fatal("forwarded keys must mark the line unfinished")
	}
}

// An open question form blocks injected text with an empty line, and
// releasing the form delivers what was held.
func TestTypingStateFormBlocksAndReleases(t *testing.T) {
	old := steerHoldBound
	steerHoldBound = 5 * time.Second
	t.Cleanup(func() { steerHoldBound = old })
	s := newTypingState()
	s.setForm(true)
	if !s.blocked() {
		t.Fatal("open form must block")
	}
	delivered := make(chan struct{}, 1)
	errs := make(chan error, 1)
	go func() {
		errs <- s.submitControl(func() error { delivered <- struct{}{}; return nil })
	}()
	select {
	case <-delivered:
		t.Fatal("message delivered into an open form")
	case <-time.After(80 * time.Millisecond):
	}
	s.setForm(false)
	select {
	case <-delivered:
	case <-time.After(2 * time.Second):
		t.Fatal("held message not delivered after the form closed")
	}
	if err := <-errs; err != nil {
		t.Fatalf("submitControl: %v", err)
	}
}

// The passive form watch (no dialog guard): an approval menu and an
// unknown menu latch the hold; a trust gate does not (the trust tap
// clears it); a composer redraw releases.
func TestFormWatchTapLatchesMenusNotTrust(t *testing.T) {
	s := newTypingState()
	tap := newFormWatchTap(s)
	var buf bytes.Buffer
	w := tap.wrap(&buf)
	if _, err := w.Write([]byte("Do you want to run this command?\r\n\u276f 1. Allow once\r\n  2. Always allow\r\n")); err != nil {
		t.Fatal(err)
	}
	if !s.blocked() {
		t.Fatal("approval menu must latch the hold without a dialog guard")
	}
	if _, err := w.Write([]byte("\x1b[2J\u276f ask anything\r\n")); err != nil {
		t.Fatal(err)
	}
	if s.blocked() {
		t.Fatal("composer redraw must release the hold")
	}
	if _, err := w.Write([]byte("Pick a theme:\r\n\u276f - dark\r\n  - light\r\n")); err != nil {
		t.Fatal(err)
	}
	if !s.blocked() {
		t.Fatal("unknown bullet menu must latch the hold (safe side)")
	}

	trustState := newTypingState()
	trustTap := newFormWatchTap(trustState)
	var tbuf bytes.Buffer
	tw := trustTap.wrap(&tbuf)
	if _, err := tw.Write([]byte("Do you trust the files in this folder?\r\n\u276f 1. Yes, I trust\r\n  2. No\r\n")); err != nil {
		t.Fatal(err)
	}
	if v := VisibleDialogGate(trustTap.tail); v.Kind == GateTrust && trustState.blocked() {
		t.Fatal("trust gate must not latch the passive watch; the trust tap clears it")
	}
}

// Form detection: known and unknown menus hold; a composer does not.
func TestLooksLikeQuestionForm(t *testing.T) {
	if !looksLikeQuestionForm("Do you want to run this?\r\n\u276f 1. Allow once\r\n  2. Always allow\r\n  3. No\r\n") {
		t.Fatal("approval menu must be a form")
	}
	if !looksLikeQuestionForm("Choose a model:\r\n\u276f 1. Alpha\r\n  2. Beta\r\n") {
		t.Fatal("unknown menu must be a form (safe side)")
	}
	if looksLikeQuestionForm("\u276f ask anything\r\n? for shortcuts\r\n") {
		t.Fatal("bare composer must not be a form")
	}
	if looksLikeQuestionForm("Steps:\r\n1. first\r\n2. second\r\n") {
		t.Fatal("numbered prose without a cursor must not be a form")
	}
	// An idle Codex screen: its own words, a message it was sent, its answer.
	if looksLikeQuestionForm("• I will look first.\r\n› Run the tests, then wait.\r\n• ok\r\n  Worked for 26s\r\n") {
		t.Error("an idle codex screen read as a form: messages to it are held for good")
	}
	if !looksLikeQuestionForm("❯ 1. Allow\r\n  2. Deny\r\n• Use arrow keys to select\r\n") {
		t.Error("the footer of a form let input through")
	}
	if !looksLikeQuestionForm("❯ Allow\r\n  - Deny\r\n  - Cancel\r\n• Enter to confirm\r\n") {
		t.Error("the footer below listed options let input through")
	}
	// The message is typed and waits for its Enter.
	if looksLikeQuestionForm("• Started `/root/x`\r\n\r\n• subagent started.\r\n  Worked for 4s\r\n› STOP of all agents, save your\r\n  work.\r\n") {
		t.Error("the text in the codex input box read as a form: its Enter is held for good")
	}
	if !looksLikeQuestionForm("❯ Allow\r\n  • Deny\r\n  • Cancel\r\n") {
		t.Error("options with a dot let input through")
	}
	if !looksLikeQuestionForm("Theme\r\n❯ Dark\r\n  - Light\r\n  - System\r\n") {
		t.Error("the cursor on a plain first choice not read as a form: an Enter would choose it")
	}
	if !looksLikeQuestionForm("• I need to know:\r\n› 1. Yes\r\n  2. No\r\n") {
		t.Error("a form below the agent's own words not read as a form")
	}
	if !looksLikeQuestionForm("Pick a theme:\r\n❯ - dark\r\n  - light\r\n") {
		t.Error("a list with the cursor on an option not read as a form")
	}
}

// The dialog guard mirrors an open form into the typing hold, and a
// held steer lands only after the person clears the form.
func TestDialogGuardFormHoldsSteer(t *testing.T) {
	oldEnter, oldResubmit := steerEnterDelay, steerResubmitDelay
	steerEnterDelay, steerResubmitDelay = time.Millisecond, time.Millisecond
	t.Cleanup(func() { steerEnterDelay, steerResubmitDelay = oldEnter, oldResubmit })
	oldBound := steerHoldBound
	steerHoldBound = 5 * time.Second
	t.Cleanup(func() { steerHoldBound = oldBound })

	typing := newTypingState()
	guard := NewDialogGuard(nil)
	guard.typing = typing
	var buf bytes.Buffer
	guard.pty = &buf
	guard.observe("Do you want to run this command?\r\n\u276f 1. Allow once\r\n  2. Always allow\r\n")
	if !typing.blocked() {
		t.Fatal("guard did not mirror the open form into the hold")
	}
	errs := make(chan error, 1)
	go func() { errs <- guard.controlLineHeld(&buf, "STEER", typing) }()
	time.Sleep(80 * time.Millisecond)
	if buf.Len() != 0 {
		t.Fatalf("steer written into an open form: %q", buf.String())
	}
	guard.observe("\x1b[2J\u276f ask anything\r\n")
	if err := <-errs; err != nil {
		t.Fatalf("controlLineHeld: %v", err)
	}
	if !strings.Contains(buf.String(), "STEER") {
		t.Fatalf("held steer not delivered after form cleared: %q", buf.String())
	}
}
