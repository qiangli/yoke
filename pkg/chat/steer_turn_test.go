package chat

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/qiangli/yoke/pkg/room"
)

func TestSteerTurnReceipt(t *testing.T) {
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	path := t.TempDir() + "/events"
	event := []byte("{\"type\":\"turn.start\"}\n")
	if err := room.Join(room.Card{ID: "seat", Nick: "seat", Mode: "interactive", PID: os.Getpid(), CtlSock: "fake", EventsPath: path, Events: true}); err != nil {
		t.Fatal(err)
	}
	old := steerSend
	t.Cleanup(func() { steerSend = old })
	for _, delay := range []time.Duration{-1, 0, 50 * time.Second} {
		if err := os.WriteFile(path, event, 0600); err != nil {
			t.Fatal(err)
		}
		synctest.Test(t, func(t *testing.T) {
			started := delay >= 0
			start := time.Now()
			steerSend = func(string, string) error {
				if started {
					time.AfterFunc(delay, func() {
						if err := os.WriteFile(path, append(event, event...), 0600); err != nil {
							t.Error(err)
						}
					})
				}
				return nil
			}
			cmd := newChatSteerCmd()
			var b bytes.Buffer
			cmd.SetErr(&b)
			cmd.SetArgs([]string{"seat", "work"})
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			want := "pending: check with bashy chat sessions"
			if started {
				want = "turn started"
				if time.Since(start) > delay+time.Second {
					t.Errorf("late receipt after %s", time.Since(start))
				}
			}
			if !strings.Contains(b.String(), want) {
				t.Errorf("want %s, got %s", want, b.String())
			}
		})
	}
}

// A steer held behind the person's typing reports held, not a bare
// pending (story b80b38a59fde): the pty layer leaves the notice in the
// capture and the receipt surfaces it.
func TestSteerReceiptHeldNotice(t *testing.T) {
	old := steerSend
	t.Cleanup(func() { steerSend = old })
	p := t.TempDir() + "/log"
	if err := os.WriteFile(p, []byte("screen"), 0600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		steerSend = func(string, string) error {
			time.AfterFunc(5*time.Second, func() {
				f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0600)
				if err == nil {
					_, _ = f.WriteString("\r\n[agent] steer held, the person is typing\r\n")
					_ = f.Close()
				}
			})
			return nil
		}
		r, err := SteerSession(room.Card{ID: "seat", Tool: "claude", CtlSock: "fake", LogPath: p}, "", "work")
		if err != nil {
			t.Fatal(err)
		}
		if !r.Held || !strings.Contains(r.TurnStatus(), "held, the person is typing") {
			t.Fatalf("receipt = %+v (%q), want held", r, r.TurnStatus())
		}
	})
}

func TestCodexInteractiveReceipt(t *testing.T) {
	old := steerSend
	defer func() { steerSend = old }()
	const working = "\x1b[25;3HWorking\x1b[25;11H(0s • \x1b[1mesc\x1b[0m to interrupt)"
	for _, tc := range []struct{ frame, want string }{
		{working, "turn started"}, {"› Working (0s • esc to interrupt)", "pending: check with bashy chat sessions"}, {"› work", "bashy chat steer seat --enter"}, {"Working (43s • esc to interrupt)", "pending: check with bashy chat sessions"}, {"› work\x1b[2J› Ask Codex", "pending: check with bashy chat sessions"},
	} {
		p := t.TempDir() + "/log"
		if err := os.WriteFile(p, []byte(working), 0600); err != nil {
			t.Fatal(err)
		}
		synctest.Test(t, func(t *testing.T) {
			steerSend = func(string, string) error {
				time.AfterFunc(48*time.Second, func() {
					if err := os.WriteFile(p, []byte(working+tc.frame), 0600); err != nil {
						t.Error(err)
					}
				})
				return nil
			}
			r, err := SteerSession(room.Card{ID: "seat", Tool: "codex", CtlSock: "fake", LogPath: p}, "", "work")
			if err != nil || !strings.Contains(r.TurnStatus(), tc.want) || strings.HasPrefix(tc.want, "pending") && strings.Contains(r.TurnStatus(), "--enter") {
				t.Errorf("%q: %s %v", tc.frame, r.TurnStatus(), err)
			}
		})
	}
}
