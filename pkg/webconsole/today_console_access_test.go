// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/room"
)

const consoleCaptureText = "CONSOLE_CAPTURE_TEXT"

// consoleSeat seats a made-up agent whose terminal capture is a plain file.
func consoleSeat(t *testing.T, agent string) {
	t.Helper()
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	dir := t.TempDir()
	card := room.Card{ID: room.AgentClaimID(agent), Tool: "claude", PID: os.Getpid(), LogPath: filepath.Join(dir, "capture"), Cols: 80, Rows: 24}
	if err := os.WriteFile(card.LogPath, []byte(consoleCaptureText+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
}

func hubHeaders(user string) func(http.Header) {
	return func(h http.Header) {
		h.Set(coopauth.HdrForwardedPrefix, "/h/fixture")
		h.Set(coopauth.HdrRemoteUser, user)
		h.Set(coopauth.HdrRemoteEmail, user)
	}
}

// consoleDial opens the mirrored terminal; on success it returns the first
// bytes of the capture it replays.
func (f *chatAccessFixture) consoleDial(path string, cookie *http.Cookie, mutate func(http.Header)) (*websocket.Conn, int, string, error) {
	f.t.Helper()
	d := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	c, resp, err := d.Dial("ws://"+f.host+path, f.header(cookie, mutate))
	code := 0
	if resp != nil {
		code = resp.StatusCode
	}
	if err != nil {
		return nil, code, "", err
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var text string
	for range 2 {
		_, b, err := c.ReadMessage()
		if err != nil {
			break
		}
		text += string(b)
		if strings.Contains(text, consoleCaptureText) {
			break
		}
	}
	_ = c.SetReadDeadline(time.Time{})
	return c, code, text, nil
}

// An agent's terminal output on the mounted Meet has its own decision: the
// owner's sign-in and the owner's device with the terminal permission and
// chat read see it; a chat-only device, a device of another person, a
// relayed phone, a foreign page, a bare loopback caller and the hub do not.
// An open stream ends when the device or its terminal permission goes.
func TestChatConsoleAccess(t *testing.T) {
	f := newChatAccessFixture(t)
	consoleSeat(t, chatAccessToA)
	path := "/meet/api/dms/" + chatAccessToA + "/console"
	base := append([]string{"today"}, defaultDeviceScope...)
	chatOnly := f.device("dev-chat", "", append(slices.Clone(base), scopeTodayChatRead, scopeTodayChatWrite))
	term := f.device("dev-term", "", append(slices.Clone(base), scopeTodayChatRead, scopePhoneTerminal))
	termNoChat := f.device("dev-term-only", "", append(slices.Clone(base), scopePhoneTerminal))
	guest := f.device("dev-guest", "guest", append(slices.Clone(base), scopeTodayChatRead, scopePhoneTerminal))
	other, err := f.s.sessions.Mint("mallory")
	if err != nil {
		t.Fatal(err)
	}
	refused := []struct {
		name   string
		cookie *http.Cookie
		mutate func(http.Header)
	}{
		{"chat-only device", chatOnly, nil},
		{"terminal device without chat read", termNoChat, nil},
		{"device of another person", guest, nil},
		{"relayed phone", term, func(h http.Header) { h.Set("X-Forwarded-For", "203.0.113.9") }},
		{"foreign Origin", term, func(h http.Header) { h.Set("Origin", "https://elsewhere.example") }},
		{"another person's session", &http.Cookie{Name: sessionCookie, Value: other}, nil},
		{"loopback caller", nil, nil},
		{"hub visitor", nil, hubHeaders("visitor@example.invalid")},
		{"hub owner name", nil, hubHeaders(currentOSUser())},
	}
	paths := []string{path, "/meet/api/dms/" + chatAccessToA + "/%63onsole", "/meet/api/dms/codex%2Dgpt5.4-mini/console"}
	for _, c := range refused {
		for _, p := range paths {
			if got := f.do("GET", p, "", c.cookie, c.mutate); got.code != http.StatusForbidden || strings.Contains(got.body, consoleCaptureText) {
				t.Errorf("%s: GET %s = %d %s", c.name, p, got.code, got.body)
			}
			if conn, code, text, err := f.consoleDial(p, c.cookie, c.mutate); err == nil {
				conn.Close()
				t.Errorf("%s: %s opened, read %q", c.name, p, text)
			} else if code != http.StatusForbidden {
				t.Errorf("%s: %s = %d %v", c.name, p, code, err)
			}
		}
	}

	// The guest keeps its own private chat history.
	if got := f.do("GET", "/meet/api/dms/"+chatAccessToA, "", guest, nil); got.code != http.StatusOK {
		t.Fatalf("guest dm = %d %s", got.code, got.body)
	}

	ownerWS, code, text, err := f.consoleDial(path, f.ownerCookie, nil)
	if err != nil || !strings.Contains(text, consoleCaptureText) {
		t.Fatalf("owner console = %d %v %q", code, err, text)
	}
	defer ownerWS.Close()
	open := func(cookie *http.Cookie) *websocket.Conn {
		t.Helper()
		c, code, text, err := f.consoleDial(path, cookie, nil)
		if err != nil || !strings.Contains(text, consoleCaptureText) {
			t.Fatalf("device console = %d %v %q", code, err, text)
		}
		return c
	}
	ended := func(c *websocket.Conn) <-chan struct{} {
		ch := make(chan struct{})
		go func() {
			defer close(ch)
			for {
				if _, _, err := c.ReadMessage(); err != nil {
					return
				}
			}
		}()
		return ch
	}
	wait := func(what string, ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the terminal stream did not end", what)
		}
	}
	refusedNow := func(what string, cookie *http.Cookie) {
		t.Helper()
		if conn, code, _, err := f.consoleDial(path, cookie, nil); err == nil {
			conn.Close()
			t.Fatalf("%s: reconnect opened", what)
		} else if code != http.StatusForbidden {
			t.Fatalf("%s: reconnect = %d %v", what, code, err)
		}
	}

	// Taking away only the terminal permission ends the stream.
	termWS := open(term)
	defer termWS.Close()
	termEnded := ended(termWS)
	if err := f.s.pairing.mutate(func(st *pairState) error {
		for i := range st.Devices {
			if st.Devices[i].ID == "dev-term" {
				st.Devices[i].Scope = slices.DeleteFunc(slices.Clone(st.Devices[i].Scope), func(a string) bool { return a == scopePhoneTerminal })
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	wait("terminal permission taken away", termEnded)
	refusedNow("terminal permission taken away", term)
	if got := f.do("GET", "/meet/api/dms/"+chatAccessToA, "", term, nil); got.code != http.StatusOK {
		t.Fatalf("device without terminal permission still reads chat: %d %s", got.code, got.body)
	}

	// Removing the device ends the stream.
	second := f.device("dev-term2", "", append(slices.Clone(base), scopeTodayChatRead, scopePhoneTerminal))
	secondWS := open(second)
	defer secondWS.Close()
	secondEnded := ended(secondWS)
	if ok, err := f.s.pairing.revoke("dev-term2"); err != nil || !ok {
		t.Fatalf("revoke = %v %v", ok, err)
	}
	wait("device removed", secondEnded)
	refusedNow("device removed", second)

	select {
	case <-ended(ownerWS):
		t.Fatal("the owner's terminal stream ended")
	case <-time.After(1500 * time.Millisecond):
	}
}
