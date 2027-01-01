// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

const viewerHolder = "the owner on the Brief page"
const viewerFrame = 64 << 10

type terminalSeat struct {
	meet.TodaySeat
	Terminal *terminalRights `json:"terminal,omitempty"`
}

type terminalRights struct {
	Watch   bool   `json:"watch"`
	Control bool   `json:"control"`
	Reason  string `json:"reason"`
}

func terminalAccess(c room.Card) *terminalRights {
	st, err := os.Lstat(c.LogPath)
	if err != nil || !st.Mode().IsRegular() || !room.LocalOwner(c) {
		return &terminalRights{Reason: "Unavailable. This launch exposes no live screen or output stream."}
	}
	if room.HasCapability(c, room.CapReplyText) {
		return &terminalRights{Watch: true, Reason: "Reply text only. This ACP session supplies answers without a terminal keyboard."}
	}
	if c.Mode == "oneshot" {
		return &terminalRights{Watch: true, Reason: "Live output only. This background task has no interactive input."}
	}
	if runtime.GOOS == "windows" || c.CtlSock == "" || !room.HasCapability(c, room.CapKeyboardControl) {
		return &terminalRights{Watch: true, Reason: "Live output only. This session does not support keyboard control."}
	}
	return &terminalRights{Watch: true, Control: true, Reason: "Interactive terminal. Take the keyboard to type in this session."}
}

// Background work has no chat seat. Resolve only the exact live window
// published for a Team member, never the launcher or a name-matched sibling.
func backgroundWindow(m team.Member) (room.Card, bool) {
	if !m.Working() || m.Session == "" || m.WindowKey == "" {
		return room.Card{}, false
	}
	c, ok := room.PeekMember(m.Session)
	return c, ok && (c.Mode == "oneshot" || c.Mode == "weave") && !chat.SteerableCard(c) && team.WindowKey(c) == m.WindowKey && room.LocalOwner(c)
}

func backgroundTerminal(key string) (room.Card, bool) {
	members, _, err := team.TeamMemberList()
	if err == nil {
		for _, m := range members {
			if m.WindowKey == key {
				return backgroundWindow(m)
			}
		}
	}
	return room.Card{}, false
}

// The standalone shell has a different gate. Neither a relay assertion nor
// loopback alone authenticates an owner here, even on a console without login.
func (s *server) localViewer(r *http.Request, upgrade bool) bool {
	if r.Context().Value(phoneConnKey{}) != nil {
		return false
	}
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	if err != nil || !net.ParseIP(peer).IsLoopback() || !ok || !addr.IP.IsLoopback() || coopauth.ArrivedViaCloud(r) {
		return false
	}
	for h := range r.Header {
		if h == "Forwarded" || strings.HasPrefix(h, "X-Forwarded-") || h == coopauth.HdrForwardedPrefix {
			return false
		}
	}
	host, port, err := net.SplitHostPort(r.Host)
	_, servedPort, _ := net.SplitHostPort(addr.String())
	if err != nil || port != servedPort || !(host == "localhost" || host == addr.IP.String()) || !s.consoleHostAllowed(r) {
		return false
	}
	scheme := "http://"
	if r.TLS != nil {
		scheme = "https://"
	}
	if upgrade || len(r.Header.Values("Origin")) > 0 {
		if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != scheme+r.Host {
			return false
		}
	}
	_, via := s.userOf(r)
	owner, _ := s.boardAnswerer(r)
	return via == "session" && owner != ""
}

type viewerSlots struct {
	mu     sync.Mutex
	count  map[string]int
	phones sync.Map // session key -> phone keyboard holder
}

func (v *viewerSlots) reserve(key string) func() {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.count[key] >= 8 {
		return nil
	}
	if v.count == nil {
		v.count = map[string]int{}
	}
	v.count[key]++
	return func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.count[key]--
		if v.count[key] == 0 {
			delete(v.count, key)
		}
	}
}

func (s *server) todayTerminal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	d, phone := s.phoneViewer(r, true)
	authorized := func() bool {
		if !phone {
			return s.localViewer(r, true)
		}
		live, ok := s.phoneViewer(r, true)
		return ok && live.ID == d.ID
	}
	if !authorized() {
		http.Error(w, "Local owner sign-in required.", 403)
		return
	}
	key := r.URL.Query().Get("key")
	if key == "" || r.URL.RawQuery != "key="+key {
		http.Error(w, "Choose one session.", 400)
		return
	}
	c, ok := meet.TodayWindow(key)
	if !ok && !phone {
		c, ok = backgroundTerminal(key)
	}
	if !ok || !terminalAccess(c).Watch {
		http.Error(w, "Screen unavailable.", 404)
		return
	}
	release := s.viewers.reserve(key)
	if release == nil {
		http.Error(w, "Too many viewers.", 429)
		return
	}
	defer release()
	capture, err := chat.OpenCapture(c.LogPath, chat.ViewerCaptureLimit)
	if err != nil {
		http.Error(w, "Screen unavailable.", 404)
		return
	}
	defer capture.Close()
	up := websocket.Upgrader{CheckOrigin: func(req *http.Request) bool { return authorized() }}
	ws, err := up.Upgrade(w, r, http.Header{"Cache-Control": {"no-store"}})
	if err != nil {
		return
	}
	defer ws.Close()
	v := viewer{ws: ws, card: c, actor: currentOSUser(), capture: capture}
	v.authorized = authorized
	v.holders = &s.viewers.phones
	v.key = key
	if phone {
		v.actor = d.ID
		v.phoneName = d.Name
		if v.phoneName == "" {
			v.phoneName = "Paired phone"
		}
		v.reclaim = make(chan chan struct{})
	}
	v.run(authorized)
}

type viewer struct {
	key, phoneName string
	holders        *sync.Map
	reclaim        chan chan struct{}
	authorized     func() bool

	ws             *websocket.Conn
	card           room.Card
	actor          string
	capture        *chat.Capture
	keyboard       *agentpty.KeyboardClient
	lost           <-chan string
	hidden         time.Time
	awaitingScreen bool
}

func (v *viewer) audit(action string) {
	auditPairEvent("terminal."+action, map[string]string{"actor": v.actor, "session": v.card.ID})
}

func (v *viewer) drop(action string) {
	if v.keyboard != nil {
		v.keyboard.Close()
		if v.reclaim != nil {
			v.holders.CompareAndDelete(v.key, v)
		}
		v.keyboard = nil
		v.lost = nil
		v.audit(action)
	}
}

func (v *viewer) message(kind, msg string) error {
	v.ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return v.ws.WriteJSON(map[string]string{"type": kind, "message": msg})
}

func (v *viewer) live() (room.Card, bool) {
	c, ok := room.PeekMember(v.card.ID)
	old := v.card
	return c, ok && c.PID == old.PID && c.OwnerPID == old.OwnerPID && c.SessionClaim == old.SessionClaim && c.HolderStart == old.HolderStart && c.LogPath == old.LogPath && c.CtlSock == old.CtlSock && room.LocalOwner(c)
}

func (v *viewer) screen(c room.Card) error {
	resized := c.Cols != v.card.Cols || c.Rows != v.card.Rows
	data, reset, partial, err := v.capture.ReadUpdate(resized)
	if err != nil {
		return err
	}
	v.card = c
	if reset {
		rights := terminalAccess(c)
		kind := "screen"
		if resized {
			kind = "geometry"
		}
		cols, rows := c.Cols, c.Rows
		if cols <= 0 || rows <= 0 {
			cols, rows = 80, 24
		}
		v.ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if err := v.ws.WriteJSON(map[string]any{"type": kind, "cols": cols, "rows": rows, "partial": partial, "control": rights.Control, "reason": rights.Reason}); err != nil {
			return err
		}
	}
	if len(data) == 0 {
		return nil
	}
	if err := v.writeCapture(data); err != nil {
		return err
	}
	// Hold at most one update in flight. A pong queued behind the binary
	// frames confirms the peer drained them. While waiting, still process
	// sign-out, keys, lease expiry and physical reclaim.
	v.awaitingScreen = true
	return v.ws.WriteControl(websocket.PingMessage, []byte("screen"), time.Now().Add(time.Second))
}

func (v *viewer) writeCapture(data []byte) error {
	// Never buffer more than one bounded capture update. After a slow
	// write the next read skips directly to the most recent screen.
	for len(data) > 0 {
		n := min(viewerFrame, len(data))
		v.ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if err := v.ws.WriteMessage(websocket.BinaryMessage, data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

type viewerInput struct {
	command string
	keys    []byte
}

func decodeViewerInput(typ int, b []byte) viewerInput {
	if typ == websocket.BinaryMessage {
		return viewerInput{keys: b, command: "keys"}
	}
	d := json.NewDecoder(bytes.NewReader(b))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return viewerInput{}
	}
	name, err := d.Token()
	var kind string
	if err != nil || name != "type" || d.Decode(&kind) != nil || d.More() {
		return viewerInput{}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return viewerInput{}
	}
	switch kind {
	case "take", "release", "hidden", "visible":
		return viewerInput{command: kind}
	}
	return viewerInput{}
}

func (v *viewer) handle(c room.Card, in viewerInput) error {
	switch in.command {
	case "take":
		if v.keyboard != nil {
			return v.message("held", "You have the keyboard. Chat waits for an unfinished line.")
		}
		rights := terminalAccess(c)
		if !rights.Control || !v.hidden.IsZero() {
			v.audit("refuse")
			return v.message("refused", "Keyboard control is unavailable.")
		}
		if v.holders != nil && v.reclaim == nil {
			if entry, ok := v.holders.Load(v.key); ok {
				holder := entry.(*viewer)
				ack := make(chan struct{})
				select {
				case holder.reclaim <- ack:
					<-ack
				case <-time.After(time.Second):
					return v.message("refused", "Waiting for "+holder.phoneName+" to return the keyboard.")
				}
			}
		}
		if v.authorized != nil && !v.authorized() {
			return io.EOF
		}
		kb, err := chat.TakeKeyboard(c, viewerHolder)
		if err != nil {
			v.audit("refuse")
			msg := "Keyboard control is unavailable."
			var held *agentpty.KeyboardHeldError
			if errors.As(err, &held) {
				who := "a terminal on this computer"
				if held.HeldBy == viewerHolder {
					who = viewerHolder
				}
				msg = "The keyboard is held by " + who + "."
			}
			return v.message("refused", msg)
		}
		if _, ok := v.live(); !ok || v.authorized != nil && !v.authorized() {
			kb.Close()
			v.audit("refuse")
			return io.EOF
		}
		v.keyboard = kb
		if v.reclaim != nil {
			v.holders.Store(v.key, v)
		}
		v.lost = kb.WatchLost()
		v.audit("take")
		return v.message("held", "You have the keyboard. Chat waits for an unfinished line.")
	case "release":
		v.drop("return")
		return v.message("watch", "Watching")
	case "hidden":
		if v.hidden.IsZero() {
			v.hidden = time.Now()
		}
	case "visible":
		v.hidden = time.Time{}
	case "keys":
		if v.keyboard != nil && len(in.keys) > 0 {
			if !room.HasCapability(c, room.CapKeyboardControl) || v.idle(time.Now()) {
				return v.lose()
			}
			if !v.hidden.IsZero() {
				v.hidden = time.Now()
			}
			if err := v.keyboard.WriteKeysUntil(in.keys, time.Now().Add(time.Second)); err != nil {
				return v.lose()
			}
		}
	default:
		return v.message("refused", "Unknown keyboard request.")
	}
	return nil
}

func (v *viewer) lose() error {
	v.drop("lose")
	return v.message("lost", "Keyboard control ended. You are watching.")
}

func viewerDeadline(now time.Time) time.Time { return now.Add(30 * time.Second) }
func (v *viewer) idle(now time.Time) bool {
	return !v.hidden.IsZero() && now.Sub(v.hidden) >= 5*time.Minute
}

// A single writer owns both the keyboard and screen. The socket reader
// services pongs even when the capture is idle.
func (v *viewer) run(authorized func() bool) {
	ws := v.ws
	ws.SetReadLimit(viewerFrame)
	deadline := viewerDeadline
	pingInterval := 10 * time.Second
	if v.reclaim != nil {
		deadline = func(now time.Time) time.Time { return now.Add(15 * time.Second) }
		pingInterval = 5 * time.Second
	}
	if !authorized() {
		return
	}
	ws.SetReadDeadline(deadline(time.Now()))
	drained := make(chan struct{}, 1)
	ws.SetPongHandler(func(data string) error {
		if data == "screen" {
			select {
			case drained <- struct{}{}:
			default:
			}
		}
		return ws.SetReadDeadline(deadline(time.Now()))
	})
	done := make(chan struct{})
	defer close(done)
	defer v.drop("lose")
	input := make(chan viewerInput)
	go func() {
		defer close(input)
		for {
			typ, b, err := ws.ReadMessage()
			if err != nil {
				return
			}
			select {
			case input <- decodeViewerInput(typ, b):
			case <-done:
				return
			}
		}
	}()
	tick := time.NewTicker(100 * time.Millisecond)
	ping := time.NewTicker(pingInterval)
	defer tick.Stop()
	defer ping.Stop()
	if c, ok := v.live(); !ok || v.screen(c) != nil {
		return
	}
	lastHolder := ""
	for {
		select {
		case ack := <-v.reclaim:
			v.drop("return")
			close(ack)
			if v.message("watch", "The owner took the keyboard back on the computer.") != nil {
				return
			}
		case <-drained:
			v.awaitingScreen = false
		case <-ping.C:
			var pingData []byte
			if v.awaitingScreen {
				pingData = []byte("screen")
			}
			if ws.WriteControl(websocket.PingMessage, pingData, time.Now().Add(time.Second)) != nil {
				return
			}
		case <-v.lost:
			if v.lose() != nil {
				return
			}
		case in, open := <-input:
			if !open || !authorized() {
				return
			}
			c, ok := v.live()
			if !ok {
				return
			}
			if v.handle(c, in) != nil {
				return
			}
			if v.keyboard != nil {
				lastHolder = ""
			}
		case now := <-tick.C:
			if !authorized() {
				return
			}
			c, ok := v.live()
			if !ok {
				v.drop("lose")
				if !room.PidAlive(v.card.PID) {
					if _, replaced := room.PeekMember(v.card.ID); !replaced {
						_ = v.writeCapture(v.capture.Drain())
					}
				}
				v.message("ended", "This session ended.")
				return
			}
			if v.keyboard != nil && (!room.HasCapability(c, room.CapKeyboardControl) || v.idle(now)) {
				if v.lose() != nil {
					return
				}
			}
			if v.reclaim == nil && v.holders != nil && v.keyboard == nil {
				name := ""
				if item, ok := v.holders.Load(v.key); ok {
					name = item.(*viewer).phoneName
				}
				if name != lastHolder {
					lastHolder = name
					msg := "Watching"
					if name != "" {
						msg = name + " has the keyboard. Take it back on this computer."
					}
					if v.message("watch", msg) != nil {
						return
					}
				}
			}
			if v.awaitingScreen {
				continue
			}
			if err := v.screen(c); err != nil && !os.IsNotExist(err) && !errors.Is(err, chat.ErrCaptureChanged) {
				return
			}
		}
	}
}
