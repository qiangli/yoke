//go:build !windows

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

// Story 43eec872b99f: one keyboard controller over the existing control
// channel. These tests name the contract before the implementation:
// exclusive acquire with a named refusal, raw keys in order feeding the
// typing hold, local reclaim, and release on disconnect.

func TestKeyboardArbiterExclusiveRefusalNamesHolder(t *testing.T) {
	kb := newKeyboardControl()
	if _, ok := kb.acquire(1, "alice"); !ok {
		t.Fatal("first acquire must succeed")
	}
	heldBy, ok := kb.acquire(2, "bob")
	if ok {
		t.Fatal("second acquire must be refused while alice holds the keyboard")
	}
	if heldBy != "alice" {
		t.Fatalf("refusal names holder %q, want alice", heldBy)
	}
	if !kb.isHolder(1) || kb.isHolder(2) {
		t.Fatal("only the acquiring connection holds the keyboard")
	}
	kb.release(2) // a non-holder releasing changes nothing
	if !kb.isHolder(1) {
		t.Fatal("non-holder release must not free the keyboard")
	}
	kb.release(1)
	if _, ok := kb.acquire(2, "bob"); !ok {
		t.Fatal("acquire after release must succeed")
	}
}

func TestKeyboardArbiterDisconnectAndLocalReclaimFree(t *testing.T) {
	kb := newKeyboardControl()
	kb.acquire(7, "alice")
	kb.dropConn(7)
	if _, ok := kb.acquire(8, "bob"); !ok {
		t.Fatal("disconnect must free the keyboard")
	}
	evicted, wasHeld := kb.reclaimLocal()
	if !wasHeld || evicted != 8 {
		t.Fatalf("reclaimLocal = %d, %v; want evicted conn 8", evicted, wasHeld)
	}
	if _, ok := kb.acquire(9, "carol"); !ok {
		t.Fatal("local reclaim must free the keyboard")
	}
	if _, wasHeld := kb.reclaimLocal(); !wasHeld {
		t.Fatal("reclaim with a holder must report held")
	}
	if _, wasHeld := kb.reclaimLocal(); wasHeld {
		t.Fatal("second reclaim with no holder must report free")
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startControlServer runs the production control-server loop on a real
// unix socket, with key bytes landing in buf and steers delivered through
// the shared typing hold.
func startControlServer(t *testing.T) (sock string, buf *lockedBuffer, typing *typingState) {
	t.Helper()
	typing = newTypingState()
	buf = &lockedBuffer{}
	srv := newControlServer(typing, buf, func(line string) error {
		if isVerbatimFrame(line) {
			return writePTYControlLine(buf, line)
		}
		return typing.submitControl(func() error { return writePTYControlLineHeld(buf, line, typing) })
	})
	short, err := os.MkdirTemp("", "kbd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	sock = filepath.Join(short, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.serveConn(c)
		}
	}()
	return sock, buf, typing
}

func TestKeyboardClientRefusalCarriesHolderAndAsk(t *testing.T) {
	sock, _, _ := startControlServer(t)
	alice, err := DialKeyboard(sock, "alice")
	if err != nil {
		t.Fatalf("alice acquire: %v", err)
	}
	defer alice.Release()
	_, err = DialKeyboard(sock, "bob")
	var held *KeyboardHeldError
	if !errors.As(err, &held) {
		t.Fatalf("bob acquire err = %v, want KeyboardHeldError", err)
	}
	if held.HeldBy != "alice" {
		t.Fatalf("held by %q, want alice", held.HeldBy)
	}
	if !strings.Contains(err.Error(), "alice") || !strings.Contains(err.Error(), "detach") {
		t.Fatalf("refusal must name the holder and how to ask for the keyboard: %v", err)
	}
}

// Controller keys reach the terminal exactly as typed and feed the same
// typing hold as local keys: a steer arriving mid-line waits, then lands
// whole after the controller submits.
func TestKeyboardKeysFeedHoldAndSteerWaits(t *testing.T) {
	oldEnter, oldResubmit := steerEnterDelay, steerResubmitDelay
	steerEnterDelay, steerResubmitDelay = time.Millisecond, time.Millisecond
	t.Cleanup(func() { steerEnterDelay, steerResubmitDelay = oldEnter, oldResubmit })

	sock, buf, typing := startControlServer(t)
	alice, err := DialKeyboard(sock, "alice")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer alice.Release()

	if err := alice.WriteKeys([]byte("half")); err != nil {
		t.Fatalf("keys: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !typing.unfinished() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !typing.unfinished() {
		t.Fatal("controller keys must feed the typing hold like local keys")
	}
	steerDone := make(chan error, 1)
	go func() { steerDone <- BrokerSay(sock, "STEER") }()
	time.Sleep(120 * time.Millisecond)
	if strings.Contains(buf.String(), "STEER") {
		t.Fatalf("steer landed in the controller's half-typed line: %q", buf.String())
	}
	if err := alice.WriteKeys([]byte("\r")); err != nil {
		t.Fatalf("enter: %v", err)
	}
	if err := <-steerDone; err != nil {
		t.Fatalf("steer: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for !strings.Contains(buf.String(), "STEER") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := buf.String()
	if !strings.Contains(got, "half\r") || !strings.Contains(got, "STEER") {
		t.Fatalf("PTY bytes = %q, want controller line then held steer", got)
	}
	if strings.Index(got, "STEER") < strings.Index(got, "half") {
		t.Fatalf("steer must land after the controller's line: %q", got)
	}
}

// --- Real-PTY cases (story 43eec872b99f) over the production Run ---
// The fixture is the line-reader from hold_line_pty_test.go on an inner
// PTY; the outer PTY master is the session's own keyboard, the control
// socket carries controllers and steers. No live agent session is ever
// touched.

// Two clients competing: the second is refused with the holder's name;
// after release it can take the keyboard.
func TestPTYKeyboardTwoClientsCompete(t *testing.T) {
	h := startHoldPTY(t)
	alice, err := DialKeyboard(h.sock, "alice")
	if err != nil {
		t.Fatalf("alice acquire: %v", err)
	}
	_, err = DialKeyboard(h.sock, "bob")
	var held *KeyboardHeldError
	if !errors.As(err, &held) || held.HeldBy != "alice" {
		t.Fatalf("bob acquire err = %v, want held-by-alice refusal", err)
	}
	if err := alice.Release(); err != nil {
		t.Fatalf("alice release: %v", err)
	}
	bob, err := DialKeyboard(h.sock, "bob")
	if err != nil {
		t.Fatalf("bob acquire after release: %v", err)
	}
	if err := bob.WriteKeys([]byte("from bob\r")); err != nil {
		t.Fatalf("bob keys: %v", err)
	}
	h.waitFor(`GOT:"from bob"`, 5*time.Second)
	_ = bob.Release()
}

// Client killed mid-line: control frees, the half-typed line is not
// submitted by anyone, the program keeps running, and a held steer is
// delivered once the local person clears the line.
func TestPTYKeyboardClientKilledMidLine(t *testing.T) {
	h := startHoldPTY(t)
	alice, err := DialKeyboard(h.sock, "alice")
	if err != nil {
		t.Fatalf("alice acquire: %v", err)
	}
	if err := alice.WriteKeys([]byte("partial")); err != nil {
		t.Fatalf("alice keys: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := alice.Close(); err != nil { // abrupt: no release frame
		t.Fatalf("alice close: %v", err)
	}
	h.assertNoGOT(400*time.Millisecond, `GOT:"partial"`)
	// Control freed on disconnect: a new controller can acquire.
	deadline := time.Now().Add(3 * time.Second)
	var carol *KeyboardClient
	for time.Now().Before(deadline) {
		if carol, err = DialKeyboard(h.sock, "carol"); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if carol == nil {
		t.Fatalf("no controller could acquire after the kill: %v", err)
	}
	_ = carol.Release()
	// The program is untouched: the local person clears the dead line
	// and a steer then lands as its own line.
	h.typeKeys("\x15")
	h.waitFor("CLR", 5*time.Second)
	h.steer("ALIVE")
	h.waitFor(`GOT:"ALIVE"`, 5*time.Second)
}

// Local reclaim: typing at the session's own keyboard takes control
// back, the remote controller is told and disconnected, and its later
// keys go nowhere.
func TestPTYKeyboardLocalReclaim(t *testing.T) {
	h := startHoldPTY(t)
	alice, err := DialKeyboard(h.sock, "alice")
	if err != nil {
		t.Fatalf("alice acquire: %v", err)
	}
	if err := alice.WriteKeys([]byte("draft")); err != nil {
		t.Fatalf("alice keys: %v", err)
	}
	time.Sleep(150 * time.Millisecond) // the server lands the controller's keys before the local person types
	lost := alice.WatchLost()
	h.typeKeys("!\r") // the local person types: control is theirs again
	h.waitFor(`GOT:"draft!"`, 5*time.Second)
	select {
	case msg := <-lost:
		if !strings.Contains(msg, "own keyboard") {
			t.Fatalf("loss notice = %q, want local-reclaim wording", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("controller was never told it lost the keyboard")
	}
	// A successor can acquire immediately; alice's socket is closed.
	bob, err := DialKeyboard(h.sock, "bob")
	if err != nil {
		t.Fatalf("bob acquire after reclaim: %v", err)
	}
	_ = bob.Release()
}

// A steer arriving while the controller is mid-line waits, then is
// delivered whole after the controller submits; after release a steer
// between lines lands promptly.
func TestPTYKeyboardSteerHeldDuringControl(t *testing.T) {
	h := startHoldPTYEnv(t, "AGENTPTY_HOLD_HAS=1")
	alice, err := DialKeyboard(h.sock, "alice")
	if err != nil {
		t.Fatalf("alice acquire: %v", err)
	}
	if err := alice.WriteKeys([]byte("half")); err != nil {
		t.Fatalf("alice keys: %v", err)
	}
	// Keys and steer travel on two connections: wait until the keys arrived.
	h.waitFor(`HAS:"half"`, 20*time.Second)
	h.steer("STEER")
	h.assertNoGOT(600*time.Millisecond, "STEER", `GOT:"half"`)
	if err := alice.WriteKeys([]byte("\r")); err != nil {
		t.Fatalf("alice enter: %v", err)
	}
	h.waitFor(`GOT:"half"`, 5*time.Second)
	h.waitFor(`GOT:"STEER"`, 5*time.Second)
	if out := h.output(); strings.Index(out, `GOT:"half"`) > strings.Index(out, `GOT:"STEER"`) {
		t.Fatalf("controller line must submit before the held steer; output:\n%s", out)
	}
	if err := alice.Release(); err != nil {
		t.Fatalf("alice release: %v", err)
	}
	h.steer("NEXT")
	h.waitFor(`GOT:"NEXT"`, 5*time.Second)
}

// Keys from a connection that does not hold the keyboard are dropped,
// and keys still in flight when control ends never land.
func TestKeyboardKeysFromNonHolderDropped(t *testing.T) {
	sock, buf, _ := startControlServer(t)
	alice, err := DialKeyboard(sock, "alice")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	raw, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Write([]byte(KeyboardKeysFrame([]byte("SNEAK")))); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	if strings.Contains(buf.String(), "SNEAK") {
		t.Fatalf("non-holder keys reached the terminal: %q", buf.String())
	}
	if err := alice.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := alice.WriteKeys([]byte("LATE")); err == nil {
		time.Sleep(120 * time.Millisecond)
		if strings.Contains(buf.String(), "LATE") {
			t.Fatalf("keys sent after release reached the terminal: %q", buf.String())
		}
	}
}
