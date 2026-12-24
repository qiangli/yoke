package chat

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/room"
)

// Story 6ee4f6878c54: `chat attach --control` against fixture programs
// only — never a live agent session. The fixture is a real program on a
// real PTY via agentpty.Run, reached exactly as production attach is:
// room card, capture file, control socket.

func TestAttachControlFlagDefaultsOff(t *testing.T) {
	cmd := newChatAttachCmd()
	f := cmd.Flags().Lookup("control")
	if f == nil {
		t.Fatal("chat attach has no --control flag")
	}
	if f.DefValue != "false" {
		t.Fatalf("--control defaults to %q, want false (attach unchanged without it)", f.DefValue)
	}
	if !strings.Contains(cmd.Short+cmd.Long, "Ctrl-]") {
		t.Fatal("attach help must document the Ctrl-] detach sequence")
	}
}

func controlCard(sock, log string, pid int) room.Card {
	return room.Card{
		ID: "fixture", Binding: "sh", CtlSock: sock, LogPath: log,
		PID: pid, Cols: 80, Rows: 24,
		Caps: []string{room.CapKeyboardControl},
	}
}

// stubControlTerminal makes the caller a person at a real terminal of
// the given size, with raw mode counted instead of applied.
func stubControlTerminal(t *testing.T, w, h int) *int {
	t.Helper()
	restores := new(int)
	oldTerm, oldRaw, oldSize := callerTerminal, controlMakeRaw, controlTermSize
	callerTerminal = func(in io.Reader, out io.Writer) bool { return true }
	_ = oldTerm
	controlMakeRaw = func() (func(), error) {
		return func() { *restores++ }, nil
	}
	controlTermSize = func() (int, int) { return w, h }
	t.Cleanup(func() { callerTerminal, controlMakeRaw, controlTermSize = oldTerm, oldRaw, oldSize })
	return restores
}

func TestAttachControlRefusesOlderSession(t *testing.T) {
	stubControlTerminal(t, 80, 24)
	c := controlCard("/tmp/none.sock", "/tmp/none.log", os.Getpid())
	c.Caps = nil // started by an older bashy: no keyboard-control cap
	err := AttachControlTo(context.Background(), strings.NewReader(""), &strings.Builder{}, &strings.Builder{}, c)
	if err == nil || !strings.Contains(err.Error(), "restart") || !strings.Contains(err.Error(), "steer") {
		t.Fatalf("err = %v, want restart-it refusal that keeps steer as the fix", err)
	}
}

func TestAttachControlRefusesPipe(t *testing.T) {
	old := callerTerminal
	callerTerminal = func(in io.Reader, out io.Writer) bool { return false }
	t.Cleanup(func() { callerTerminal = old })
	c := controlCard("/tmp/none.sock", "/tmp/none.log", os.Getpid())
	err := AttachControlTo(context.Background(), strings.NewReader(""), &strings.Builder{}, &strings.Builder{}, c)
	if err == nil || !strings.Contains(err.Error(), "chat steer") {
		t.Fatalf("err = %v, want pipe/agent refusal naming chat steer", err)
	}
}

func TestAttachControlRefusesWindows(t *testing.T) {
	stubControlTerminal(t, 80, 24)
	old := controlGOOS
	controlGOOS = "windows"
	t.Cleanup(func() { controlGOOS = old })
	c := controlCard("/tmp/none.sock", "/tmp/none.log", os.Getpid())
	err := AttachControlTo(context.Background(), strings.NewReader(""), &strings.Builder{}, &strings.Builder{}, c)
	if err == nil || !strings.Contains(err.Error(), "Windows") || !strings.Contains(err.Error(), "steer") {
		t.Fatalf("err = %v, want clear Windows refusal with steer as the fix", err)
	}
}

// fixtureSession runs prog on a real PTY with a control socket and a
// capture file, and returns its room card plus a wait for Run to end.
func fixtureSession(t *testing.T, prog string, args ...string) (room.Card, chan struct{}) {
	t.Helper()
	short, err := os.MkdirTemp("", "afx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(short) })
	sock := filepath.Join(short, "s.sock")
	logPath := filepath.Join(short, "cap.log")
	lf, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lf.Close() })
	pidFile := filepath.Join(short, "pid")
	wrapArgs := append([]string{"-c", `echo $$ > "$1"; shift; exec "$@"`, "sh", pidFile, prog}, args...)
	cmd := exec.Command("/bin/sh", wrapArgs...)
	cmd.Dir = short
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = agentpty.Run(cmd, lf, agentpty.Options{CtlSock: sock, Capture: true})
	}()
	deadline := time.Now().Add(10 * time.Second)
	var pid int
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			if b, rerr := os.ReadFile(pidFile); rerr == nil {
				if n, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && n > 0 {
					pid = n
					break
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("fixture program never started")
	}
	return controlCard(sock, logPath, pid), done
}

type lockedBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *lockedBuilder) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *lockedBuilder) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func waitContains(t *testing.T, s *lockedBuilder, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(s.String(), want) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q; output:\n%s", want, s.String())
}

// Interactive shell through attach: keys pass, Ctrl-] detaches with the
// terminal restored and the program alive, and re-attach reaches the
// same process.
func TestAttachControlShellDetachAndReattach(t *testing.T) {
	restores := stubControlTerminal(t, 80, 24)
	card, _ := fixtureSession(t, "/bin/sh")

	out, errOut := &lockedBuilder{}, &lockedBuilder{}
	inR, inW, _ := os.Pipe()
	attachDone := make(chan error, 1)
	go func() { attachDone <- AttachControlTo(context.Background(), inR, out, errOut, card) }()
	if _, err := inW.Write([]byte("echo MARK-$((6*7))\r")); err != nil {
		t.Fatal(err)
	}
	waitContains(t, out, "MARK-42")
	if _, err := inW.Write([]byte{0x1d}); err != nil { // Ctrl-] detaches
		t.Fatal(err)
	}
	if err := <-attachDone; err != nil {
		t.Fatalf("attach: %v", err)
	}
	if *restores != 1 {
		t.Fatalf("terminal restored %d times on detach, want 1", *restores)
	}
	if !room.PidAlive(card.PID) {
		t.Fatal("detach ended the fixture program")
	}

	// Re-attach to the same process and use it again.
	inR2, inW2, _ := os.Pipe()
	attachDone2 := make(chan error, 1)
	go func() { attachDone2 <- AttachControlTo(context.Background(), inR2, out, errOut, card) }()
	if _, err := inW2.Write([]byte("echo AGAIN\r")); err != nil {
		t.Fatal(err)
	}
	waitContains(t, out, "AGAIN")
	if _, err := inW2.Write([]byte{0x1d}); err != nil {
		t.Fatal(err)
	}
	if err := <-attachDone2; err != nil {
		t.Fatalf("re-attach: %v", err)
	}
	_ = inW.Close()
	_ = inW2.Close()
}

// Edit and save a file in vi through attach.
func TestAttachControlViEditSave(t *testing.T) {
	// The fixture shell's cwd is the session dir; edit a file there.
	card, _ := fixtureSession(t, "/bin/sh")
	restores := stubControlTerminal(t, 80, 24)
	_ = restores
	out, errOut := &lockedBuilder{}, &lockedBuilder{}
	inR, inW, _ := os.Pipe()
	attachDone := make(chan error, 1)
	go func() { attachDone <- AttachControlTo(context.Background(), inR, out, errOut, card) }()
	// Drive vi inside the shell: open, insert, save, quit, detach.
	for _, keys := range []string{"vi note.txt\r", "ihello\x1b", ":wq\r", "\x1d"} {
		if _, err := inW.Write([]byte(keys)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err := <-attachDone; err != nil {
		t.Fatalf("attach: %v", err)
	}
	// The file lives in the fixture's cwd (the session working dir).
	found := ""
	_ = filepath.Walk(filepath.Dir(card.LogPath), func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Name() == "note.txt" {
			found = p
		}
		return nil
	})
	if found == "" {
		t.Fatalf("vi never saved note.txt; output:\n%s", out.String())
	}
	b, err := os.ReadFile(found)
	if err != nil || strings.TrimSpace(string(b)) != "hello" {
		t.Fatalf("note.txt = %q, %v; want hello", b, err)
	}
	_ = inW.Close()
}

// Session exit while attached ends the attach and restores the terminal.
func TestAttachControlSessionExit(t *testing.T) {
	restores := stubControlTerminal(t, 80, 24)
	card, runDone := fixtureSession(t, "/bin/sh")
	out, errOut := &lockedBuilder{}, &lockedBuilder{}
	inR, inW, _ := os.Pipe()
	attachDone := make(chan error, 1)
	go func() { attachDone <- AttachControlTo(context.Background(), inR, out, errOut, card) }()
	if _, err := inW.Write([]byte("exit\r")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-attachDone:
		if err != nil {
			t.Fatalf("attach on session exit: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("attach did not end when the session exited")
	}
	<-runDone
	if *restores != 1 {
		t.Fatalf("terminal restored %d times on session exit, want 1", *restores)
	}
	if !strings.Contains(errOut.String(), "session ended") {
		t.Fatalf("errOut = %q, want a session-ended notice", errOut.String())
	}
	_ = inW.Close()
}

// A size mismatch is stated; the session keeps its size.
func TestAttachControlSizeMismatchStated(t *testing.T) {
	stubControlTerminal(t, 120, 40) // caller 120x40, session card 80x24
	card, _ := fixtureSession(t, "/bin/sh")
	out, errOut := &lockedBuilder{}, &lockedBuilder{}
	inR, inW, _ := os.Pipe()
	attachDone := make(chan error, 1)
	go func() { attachDone <- AttachControlTo(context.Background(), inR, out, errOut, card) }()
	if _, err := inW.Write([]byte{0x1d}); err != nil {
		t.Fatal(err)
	}
	if err := <-attachDone; err != nil {
		t.Fatalf("attach: %v", err)
	}
	if !strings.Contains(errOut.String(), "keeps its size") {
		t.Fatalf("errOut = %q, want the size-mismatch notice", errOut.String())
	}
	_ = inW.Close()
	_ = out
}
