//go:build !windows

package chat

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestSteerSourceEnterVerify(t *testing.T) {
	root := t.TempDir()
	bhome := filepath.Join(root, ".bashy")
	t.Setenv("HOME", root)
	t.Setenv("BASHY_HOME", bhome)
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(bhome, "room"))
	t.Setenv("BASHY_ASK_DIR", filepath.Join(bhome, "ask"))

	oldDelay := steerVerifyEnterDelay
	oldSend := steerSend
	oldSys := steerSystemSend
	oldProve := proveCaller
	oldSender := steerSender
	oldOpened := healOpenedByPerson
	oldBefore := beforeVerifiedEnterKey
	t.Cleanup(func() {
		steerVerifyEnterDelay = oldDelay
		steerSend = oldSend
		steerSystemSend = oldSys
		proveCaller = oldProve
		steerSender = oldSender
		healOpenedByPerson = oldOpened
		beforeVerifiedEnterKey = oldBefore
	})

	steerVerifyEnterDelay = 5 * time.Millisecond
	proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Person: true}, nil }
	steerSender = func(string) bus.MessageSender { return bus.MessageSender{Name: "alice"} }
	healOpenedByPerson = func(room.Card) bool { return false }

	logPath := filepath.Join(root, "session.log")
	card := room.Card{
		ID:      "codex-worker",
		Member:  "codex-worker",
		Nick:    "codex-worker",
		Tool:    "codex",
		Mode:    "session",
		PID:     os.Getpid(),
		CtlSock: filepath.Join(root, "fake.sock"),
		LogPath: logPath,
	}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(card.ID) })

	var sentFrames []string
	var screenOnSteer string
	recordSend := func(_ string, frame string) error {
		sentFrames = append(sentFrames, frame)
		if !strings.HasPrefix(frame, "\x00") && screenOnSteer != "" {
			_ = os.WriteFile(logPath, []byte(screenOnSteer), 0o600)
		}
		return nil
	}
	steerSend = recordSend
	steerSystemSend = recordSend

	typedLine := (bus.MessageSender{Name: "alice"}).SteerLine("check sprint 994")

	// Use steerCard directly to test source delivery + verify without steerSession's 60s codex receipt wait.
	steerOnce := func(target room.Card) error {
		_, err := steerCard(target, "alice", "check sprint 994", steerSend, guardSteer)
		return err
	}

	// 1. Lost Enter at delivery: composer still holds the exact typed line -> 1 verified Enter sent.
	sentFrames = nil
	screenOnSteer = "Worked for 12s\r\n› " + typedLine + "\r\n? for shortcuts\r\n"
	if err := steerOnce(card); err != nil {
		t.Fatal(err)
	}
	if len(sentFrames) != 2 || !strings.HasPrefix(sentFrames[1], "\x00E") {
		t.Fatalf("expected text frame + verified Enter frame, got %d frames: %q", len(sentFrames), sentFrames)
	}

	// 2. Normal delivery: input line cleared / turn started -> no extra Enter sent.
	sentFrames = nil
	screenOnSteer = "Working (0s • esc to interrupt)\r\n"
	if err := steerOnce(card); err != nil {
		t.Fatal(err)
	}
	if len(sentFrames) != 1 {
		t.Fatalf("expected only text frame when turn started, got %d: %q", len(sentFrames), sentFrames)
	}

	// 3. Unknown menu with highlighted choice (not matched by ParseWait due to extra status lines) -> no Enter.
	sentFrames = nil
	screenOnSteer = "Choose action\r\n› 1. Deploy now\r\n  2. Cancel\r\nstatus row 1\r\nstatus row 2\r\nstatus row 3\r\n"
	if err := steerOnce(card); err != nil {
		t.Fatal(err)
	}
	if len(sentFrames) != 1 {
		t.Fatalf("unknown menu must receive no Enter, got %d: %q", len(sentFrames), sentFrames)
	}

	// 4. Different or half-typed text in composer -> no Enter.
	sentFrames = nil
	screenOnSteer = "Worked for 12s\r\n› half-typed command\r\n? for shortcuts\r\n"
	if err := steerOnce(card); err != nil {
		t.Fatal(err)
	}
	if len(sentFrames) != 1 {
		t.Fatalf("half-typed composer text must receive no Enter, got %d: %q", len(sentFrames), sentFrames)
	}

	// 5. Screen changes between check and send (H2) -> no Enter.
	sentFrames = nil
	screenOnSteer = "Worked for 12s\r\n› " + typedLine + "\r\n? for shortcuts\r\n"
	beforeVerifiedEnterKey = func(room.Card) {
		_ = os.WriteFile(logPath, []byte("Choose action\r\n› 1. Deploy now\r\n  2. Cancel\r\n"), 0o600)
	}
	if err := steerOnce(card); err != nil {
		t.Fatal(err)
	}
	beforeVerifiedEnterKey = nil
	if len(sentFrames) != 1 {
		t.Fatalf("changed screen before Enter must send no key, got %d: %q", len(sentFrames), sentFrames)
	}

	// 6. Attended interactive terminal is off by default, and per-session switch can turn it on.
	attCard := card
	attCard.ID = "attended-win"
	attCard.Member = "attended-win"
	attCard.Mode = "interactive"
	if err := room.Join(attCard); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(attCard.ID) })
	healOpenedByPerson = func(c room.Card) bool { return c.ID == "attended-win" }

	sentFrames = nil
	screenOnSteer = "Worked for 12s\r\n› " + typedLine + "\r\n? for shortcuts\r\n"
	if err := steerOnce(attCard); err != nil {
		t.Fatal(err)
	}
	if len(sentFrames) != 1 {
		t.Fatalf("attended terminal must not get automatic Enter by default, got %d: %q", len(sentFrames), sentFrames)
	}

	on := true
	if _, err := teamrun.SetHealSetting(nil, attCard.ID, &on); err != nil {
		t.Fatal(err)
	}
	sentFrames = nil
	if err := steerOnce(attCard); err != nil {
		t.Fatal(err)
	}
	if len(sentFrames) != 2 || !strings.HasPrefix(sentFrames[1], "\x00E") {
		t.Fatalf("explicit per-session switch on should allow verified Enter, got %d: %q", len(sentFrames), sentFrames)
	}

	// 7. Live DialogGuard check: VerifiedEnterFrame writes '\r' only when composer matches and nobody is typing.
	var ptyBuf bytes.Buffer
	guard := agentpty.NewDialogGuard(nil)
	screenText := "Worked for 12s\r\n› " + typedLine + "\r\n? for shortcuts\r\n"
	guard.ObserveScreen(screenText)
	hash := agentpty.WaitScreenKey(screenText)
	frame := agentpty.VerifiedEnterFrame(hash, typedLine)

	// While a person has half-typed bytes, VerifiedEnterFrame is refused and writes nothing.
	guard.FeedPersonKeys([]byte("wip"))
	if err := guard.HandleControlFrame(&ptyBuf, frame); err == nil {
		t.Fatal("expected refusal while person is typing")
	}
	if ptyBuf.Len() != 0 {
		t.Fatalf("wrote %q while person was typing", ptyBuf.String())
	}

	// Once the person clears their line (Ctrl-U), VerifiedEnterFrame writes single '\r'.
	guard.FeedPersonKeys([]byte{0x15})
	if err := guard.HandleControlFrame(&ptyBuf, frame); err != nil {
		t.Fatalf("DialogGuard verified Enter failed: %v", err)
	}
	if ptyBuf.String() != "\r" {
		t.Fatalf("ptyBuf = %q, want single '\\r'", ptyBuf.String())
	}
}
