// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build !windows

package webconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

func TestViewerWorker(t *testing.T) {
	dir := os.Getenv("VIEWER_WORKER_DIR")
	if dir == "" {
		return
	}
	child := exec.Command("/bin/sh", "-c", `echo READY; while IFS= read -r line; do printf '%s\n' "$line" >> input; printf 'read %s\n' "$line"; done`)
	child.Dir = dir
	_, _, err := agentpty.Run(child, nil, agentpty.Options{CtlSock: filepath.Join(dir, "ctl"), MaxRuntime: 40 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
}

type ptySuite struct {
	h        http.Handler
	t        *testing.T
	dir, key string
	outer    *os.File
	c        room.Card
	s        *server
	url      string
	headers  http.Header
	cookie   *http.Cookie
}

func viewerWait(t *testing.T, why string, fn func() bool) {
	t.Helper()
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if fn() {
			return
		}
	}
	t.Fatal(why)
}

func newPTYSuite(t *testing.T) *ptySuite {
	t.Helper()
	isolateNeedsStore(t)
	h, s, cookie := newTodayChatTestServer(t)
	dir, err := os.MkdirTemp("/tmp", "viewer-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("BASHY_AUDIT", filepath.Join(dir, "audit"))
	cmd := exec.Command(os.Args[0], "-test.run=^TestViewerWorker$")
	cmd.Env = append(os.Environ(), "VIEWER_WORKER_DIR="+dir)
	master, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "screen")
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); io.Copy(f, master) }()
	t.Cleanup(func() { master.Close(); cmd.Process.Kill(); cmd.Wait(); <-done; f.Close() })
	viewerWait(t, "missing PTY ready", func() bool { b, _ := os.ReadFile(logPath); return bytes.Contains(b, []byte("READY")) })
	c := room.Card{ID: "viewer-fixture", Mode: "interactive", Tool: "fixture", PID: cmd.Process.Pid, CtlSock: filepath.Join(dir, "ctl"), LogPath: logPath, Cols: 80, Rows: 24, Caps: []string{room.CapKeyboardControl}}
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(c.ID) })
	c, ok, err := room.Find(c.ID)
	if err != nil || !ok || c.HolderStart == "" {
		t.Fatal("no worker", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Test-Remote") != "" {
			r.RemoteAddr = "192.0.2.5:5100"
		}
		if r.Header.Get("Test-Phone") != "" {
			r = r.WithContext(context.WithValue(r.Context(), phoneConnKey{}, new(phoneConn)))
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	key := team.ConversationKey(fmt.Sprintf("session:%s:%d:%s", c.ID, c.PID, c.HolderStart))
	return &ptySuite{h: h, t: t, s: s, outer: master, c: c, key: key, dir: dir, cookie: cookie, url: "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/today/terminal?key=" + key, headers: http.Header{"Origin": {srv.URL}, "Cookie": {cookie.String()}}}
}

func (f *ptySuite) dial() *websocket.Conn {
	f.t.Helper()
	ws, r, err := websocket.DefaultDialer.Dial(f.url, f.headers)
	if err != nil {
		f.t.Fatalf("viewer upgrade: %v %v", err, r)
	}
	f.t.Cleanup(func() { ws.Close() })
	f.expect(ws, "screen")
	return ws
}

func (f *ptySuite) expect(ws *websocket.Conn, kind string) string {
	f.t.Helper()
	ws.SetReadDeadline(time.Now().Add(4 * time.Second))
	for {
		typ, b, e := ws.ReadMessage()
		if e != nil {
			if n, ok := e.(net.Error); ok && n.Timeout() {
				f.t.Fatalf("timeout awaiting %s", kind)
			}
			if kind == "closed" {
				return ""
			}
			f.t.Fatalf("want %s: %v", kind, e)
		}
		if typ == websocket.BinaryMessage {
			continue
		}
		var v struct{ Type, Message string }
		if json.Unmarshal(b, &v) != nil {
			f.t.Fatal("bad control")
		}
		if v.Type == kind {
			return v.Message
		}
		if kind != "closed" && v.Type != "geometry" {
			f.t.Fatalf("wanted %s got %s", kind, v.Type)
		}
	}
}

func (f *ptySuite) control(ws *websocket.Conn, kind, want string) string {
	f.t.Helper()
	if err := ws.WriteJSON(map[string]string{"type": kind}); err != nil {
		f.t.Fatal(err)
	}
	return f.expect(ws, want)
}

func (f *ptySuite) reject(url string, h http.Header) {
	f.t.Helper()
	ws, r, err := websocket.DefaultDialer.Dial(url, h)
	if err == nil {
		ws.Close()
		f.t.Fatal("unexpected terminal upgrade")
	}
	if r == nil || r.StatusCode < 400 || r.StatusCode >= 500 {
		f.t.Fatalf("expected explicit refusal: %v", r)
	}
	r.Body.Close()
}

func (f *ptySuite) input() string {
	b, _ := os.ReadFile(filepath.Join(f.dir, "input"))
	return string(b)
}

func TestTodayTerminalGate(t *testing.T) {
	f := newPTYSuite(t)
	for _, origin := range []string{"", "null", "bad", "https" + f.headers.Get("Origin")[4:], "http://localhost:3", f.headers.Get("Origin") + "/path"} {
		h := f.headers.Clone()
		if origin == "" {
			h.Del("Origin")
		} else {
			h.Set("Origin", origin)
		}
		f.reject(f.url, h)
	}
	h := f.headers.Clone()
	h.Set("Test-Remote", "true")
	f.reject(f.url, h)
	h = f.headers.Clone()
	h.Set("Host", "127.0.0.1:1")
	h.Set("Origin", "http://127.0.0.1:1")
	f.reject(f.url, h)
	h = f.headers.Clone()
	h.Del("Cookie")
	f.reject(f.url, h)
	h = f.headers.Clone()
	h.Set("Host", "untrusted.invalid")
	h.Set("Origin", "http://untrusted.invalid")
	f.reject(f.url, h)
	a, b := f.dial(), f.dial()
	f.control(a, "take", "held")
	f.s.sessions.Revoke(f.cookie.Value)
	f.expect(a, "closed")
	f.expect(b, "closed")
	f.reject(f.url, f.headers)
}

func TestTodayTerminalLocalOnly(t *testing.T) {
	f := newPTYSuite(t)
	f.s.pairing = newPairStore(filepath.Join(f.dir, "pair.json"))
	mobile := f.headers.Clone()
	mobile.Set("Test-Phone", "true")
	f.reject(f.url, mobile)
	for _, scope := range [][]string{{"today"}, {"terminal"}, {"team", "today", "terminal", "team:write"}} {
		_, secret, err := f.s.pairing.issueTicket(scope, time.Hour, 0)
		if err != nil {
			t.Fatal(err)
		}
		// Recreate a ticket issued before Today Terminal existed.
		if err := f.s.pairing.mutate(func(st *pairState) error {
			st.Tickets[len(st.Tickets)-1].Scope = scope
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		d, err := f.s.pairing.redeem(secret, "phone", "test")
		if err != nil {
			t.Fatal(err)
		}
		token, err := f.s.sessions.Mint(deviceSubject(currentOSUser(), d.ID))
		if err != nil {
			t.Fatal(err)
		}
		h := f.headers.Clone()
		h.Set("Cookie", sessionCookie+"="+token)
		f.reject(f.url, h)
		if f.s.scopeAllows(d.Scope, "/api/today/terminal") {
			t.Fatal("granted terminal to phone")
		}
	}
	for _, k := range []string{coopauth.HdrForwardedPrefix, "X-Forwarded-Host", "Forwarded"} {
		h := f.headers.Clone()
		h.Set(k, "/matrix/h/host/app/console")
		f.reject(f.url, h)
	}
}

func TestTodayTerminalFrames(t *testing.T) {
	f := newPTYSuite(t)
	ws := f.dial()
	if err := ws.WriteMessage(websocket.BinaryMessage, bytes.Repeat([]byte("x"), 64<<10)); err != nil {
		t.Fatal(err)
	}
	ws.WriteMessage(websocket.BinaryMessage, []byte("ignored\r"))
	f.control(ws, "take", "held")
	ws.WriteMessage(websocket.BinaryMessage, []byte("typed\r"))
	viewerWait(t, "no typing", func() bool { return f.input() == "typed\n" })
	for _, bad := range []string{"plain", `{"type":"size","rows":12}`, `{"type":"bad"}`, `{"type":"take","extra":"key"}`} {
		if err := ws.WriteMessage(websocket.TextMessage, []byte(bad)); err != nil {
			t.Fatal(err)
		}
		f.expect(ws, "refused")
	}
	if err := ws.WriteMessage(websocket.BinaryMessage, nil); err != nil {
		t.Fatal(err)
	}
	w, err := ws.NextWriter(websocket.BinaryMessage)
	if err != nil {
		t.Fatal(err)
	}
	for range 16 {
		if _, err := w.Write(bytes.Repeat([]byte("x"), 4096)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Write([]byte{13}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	f.expect(ws, "closed")
	if f.input() != "typed\n" {
		t.Fatal("invalid input reached worker")
	}
}

func TestTodayTerminalLaunch(t *testing.T) {
	f := newPTYSuite(t)
	shell := f.c
	shell.ID = "shell:fixture"
	shell.Mode = "shell"
	if err := room.Join(shell); err != nil {
		t.Fatal(err)
	}
	defer room.RemoveMember(shell.ID)
	shellKey := team.ConversationKey(fmt.Sprintf("session:%s:%d:%s", shell.ID, shell.PID, shell.HolderStart))
	f.reject(strings.TrimSuffix(f.url, f.key)+shellKey, f.headers)
	for _, suffix := range []string{"x", "&path=/tmp", "&pid=1", "&socket=ctl", "&key=again"} {
		f.reject(f.url+suffix, f.headers)
	}
	a, b := f.dial(), f.dial()
	f.control(a, "take", "held")
	if _, ok, err := room.RemoveMember(f.c.ID); err != nil || !ok {
		t.Fatal("remove launch", err)
	}
	replacement := f.c
	replacement.PID = os.Getpid()
	replacement.HolderStart = ""
	if err := room.Join(replacement); err != nil {
		t.Fatal(err)
	}
	b.WriteJSON(map[string]string{"type": "take"})
	a.WriteMessage(websocket.BinaryMessage, []byte("late\r"))
	f.expect(a, "closed")
	f.expect(b, "closed")
	if f.input() != "" {
		t.Fatal("typed after replacement")
	}
	f.reject(f.url, f.headers)
}

func TestTodayTerminalExclusive(t *testing.T) {
	f := newPTYSuite(t)
	a, b := f.dial(), f.dial()
	f.control(a, "take", "held")
	if msg := f.control(b, "take", "refused"); !strings.Contains(msg, "Brief") {
		t.Fatal(msg)
	}
	b.WriteMessage(websocket.BinaryMessage, []byte("ignored\r"))
	f.control(a, "release", "watch")
	f.control(b, "take", "held")
	f.control(b, "release", "watch")
	kb, err := agentpty.DialKeyboard(f.c.CtlSock, "private-operator")
	if err != nil {
		t.Fatal(err)
	}
	defer kb.Close()
	if msg := f.control(a, "take", "refused"); !strings.Contains(msg, "a terminal on this computer") || strings.Contains(msg, "private-operator") {
		t.Fatal(msg)
	}
	if f.input() != "" {
		t.Fatal("typed without lease")
	}
}

func TestTodayTerminalDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var v viewer
		v.handle(room.Card{}, viewerInput{command: "hidden"})
		deadline := viewerDeadline(time.Now())
		time.Sleep(30*time.Second - time.Nanosecond)
		if !time.Now().Before(deadline) {
			t.Fatal("early pong timeout")
		}
		time.Sleep(time.Nanosecond)
		if !time.Now().Equal(deadline) {
			t.Fatal("late pong timeout")
		}
		v.handle(room.Card{}, viewerInput{command: "hidden"})
		time.Sleep(270*time.Second - time.Nanosecond)
		if v.idle(time.Now()) {
			t.Fatal("hidden keyboard expired early")
		}
		time.Sleep(time.Nanosecond)
		if !v.idle(time.Now()) {
			t.Fatal("hidden keyboard not expired")
		}
		v.handle(room.Card{}, viewerInput{command: "visible"})
		if v.idle(time.Now()) {
			t.Fatal("visible watcher still idle")
		}
	})
	f := newPTYSuite(t)
	ws := f.dial()
	f.control(ws, "take", "held")
	ws.UnderlyingConn().Close()
	viewerWait(t, "lease stayed after tab loss", func() bool {
		kb, err := agentpty.DialKeyboard(f.c.CtlSock, "next")
		if err != nil {
			return false
		}
		kb.Close()
		return true
	})
}

func TestTodayTerminalLocalReclaim(t *testing.T) {
	f := newPTYSuite(t)
	ws := f.dial()
	f.control(ws, "take", "held")
	ws.WriteMessage(websocket.BinaryMessage, []byte("half"))
	viewerWait(t, "keyboard did not begin line", func() bool { b, _ := os.ReadFile(f.c.LogPath); return bytes.Contains(b, []byte("half")) })
	done := make(chan error, 1)
	go func() { done <- agentpty.BrokerSay(f.c.CtlSock, "STEER") }()
	time.Sleep(150 * time.Millisecond)
	if f.input() != "" {
		t.Fatal("mixed steering with partial input")
	}
	ws.WriteMessage(websocket.BinaryMessage, []byte("line\r"))
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("steer lost")
	}
	viewerWait(t, "wrong delivery order", func() bool { return f.input() == "halfline\nSTEER\n" })
	f.outer.WriteString("local\r")
	f.expect(ws, "lost")
	ws.WriteMessage(websocket.BinaryMessage, []byte("ignored\r"))
	viewerWait(t, "lost local input", func() bool { return strings.HasSuffix(f.input(), "local\n") })
}

func TestTodayTerminalBackpressure(t *testing.T) {
	f := newPTYSuite(t)
	var viewers []*websocket.Conn
	for range 8 {
		viewers = append(viewers, f.dial())
	}
	f.reject(f.url, f.headers)
	// A different session is still watchable. Stalling seven readers of
	// the first capture must not stall its producer or the eighth viewer.
	other := f.c
	other.ID = "viewer-two"
	other.LogPath = filepath.Join(f.dir, "other")
	if err := os.WriteFile(other.LogPath, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := room.Join(other); err != nil {
		t.Fatal(err)
	}
	defer room.Leave(other.ID)
	second := *f
	second.url = strings.TrimSuffix(f.url, f.key) + team.ConversationKey(fmt.Sprintf("session:%s:%d:%s", other.ID, other.PID, other.HolderStart))
	second.dial().Close()
	log, err := os.OpenFile(f.c.LogPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	check := func(c *websocket.Conn) {
		t.Helper()
		c.SetReadDeadline(time.Now().Add(6 * time.Second))
		for {
			typ, b, err := c.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			if typ == websocket.BinaryMessage && bytes.Contains(b, []byte("LAST-UPDATE")) {
				return
			}
		}
	}
	for range 32 {
		if _, err := log.Write(bytes.Repeat([]byte("chunk\r\n"), 65536)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := log.WriteString("LAST-UPDATE"); err != nil {
		t.Fatal(err)
	}
	check(viewers[1])
	time.Sleep(250 * time.Millisecond)
	check(viewers[2])
	viewers[0].Close()
	time.Sleep(250 * time.Millisecond)
	f.dial()
}

func TestTodayTerminalAudit(t *testing.T) {
	f := newPTYSuite(t)
	ws, other := f.dial(), f.dial()
	f.control(ws, "take", "held")
	f.control(other, "take", "refused")
	ws.WriteMessage(websocket.BinaryMessage, []byte("private-marker\r"))
	viewerWait(t, "missing typed marker", func() bool { return strings.Contains(f.input(), "private-marker") })
	f.control(ws, "release", "watch")
	f.control(ws, "take", "held")
	f.outer.WriteString("local\r")
	f.expect(ws, "lost")
	viewerWait(t, "missing audit", func() bool {
		b, _ := os.ReadFile(pairAuditPath())
		for _, action := range []string{"take", "refuse", "return", "lose"} {
			if !bytes.Contains(b, []byte("terminal."+action)) {
				return false
			}
		}
		return bytes.Contains(b, []byte(f.c.ID)) && !bytes.Contains(b, []byte("private-marker"))
	})
}
