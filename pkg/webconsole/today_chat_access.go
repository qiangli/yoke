// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/hostauth"
	"github.com/qiangli/yoke/pkg/meet"
)

// chatAccess is the one decision "may this request read (write=false) or
// write (write=true) the owner's conversations". The chat rooms of the
// mounted Meet and its event stream ask it, on every action and again while
// a stream is open.
//
//   - The owner signed in on this computer: read and write.
//   - The owner's directly paired phone: the live pairing record is read
//     again now; read needs today.chat.read, write needs today.chat.read
//     and today.chat.write. Pairing alone grants nothing; a device paired
//     for another person, a peer grant or a relayed request gets nothing.
//   - Everyone else (visitor, another person, a foreign Origin or Host, and
//     a bare loopback caller even when the console's login is off): nothing.
//     With login off every process on this computer reaches loopback, so
//     only the owner's password sign-in (the session the console mints at
//     /login, as Today chat asks for) counts as the owner. Agents invited
//     to a group answer inside the Meet process, never over HTTP.
//
// The hub is not decided here yet: a request that arrived through the
// hosted relay is refused until the hub part adds its own branch.
func (s *server) chatAccess(r *http.Request, write bool) (string, bool) {
	if coopauth.ArrivedViaCloud(r) {
		return "", false // the hub's signed-in owner goes here later.
	}
	if !s.consoleHostAllowed(r) || checkChatOriginAndHost(r, []string{r.Host}) != nil || !isSameOrigin(r) {
		return "", false
	}
	owner := currentOSUser()
	if user, _ := s.userOf(r); user != "" {
		if _, id, isDevice := splitDeviceSubject(user); isDevice {
			if s.pairing == nil || phoneForwarded(r) {
				return "", false
			}
			st, err := s.pairing.load()
			if err != nil {
				return "", false
			}
			d, live := st.findDevice(id, time.Now())
			if !live || d.Peer != nil || d.Principal != "" && !hostauth.SameUser(d.Principal, owner) {
				return "", false
			}
			if !slices.Contains(d.Scope, scopeTodayChatRead) || write && !slices.Contains(d.Scope, scopeTodayChatWrite) {
				return "", false
			}
			return owner, true
		}
	}
	if o, _ := s.boardAnswerer(r); o != "" && hostauth.SameUser(o, owner) {
		return owner, true
	}
	return "", false
}

// chatRooms puts chatAccess in front of the mounted Meet for every caller
// that is not the owner's own sign-in: a "meet" panel scope (or Meet's
// loopback rule) keeps ordinary meetings, but the owner's chat rooms need
// the conversation decision on every route and on the open streams. The
// owner's signed-in requests pass unchanged.
func (s *server) chatRooms(mount string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.chatGuarded(r) {
			next.ServeHTTP(w, r)
			return
		}
		p := strings.TrimPrefix(r.URL.Path, mount)
		refuse := func() {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "This device does not have permission for chat."})
		}
		switch {
		case p == "/api/rooms" && r.Method == http.MethodGet:
			if _, ok := s.chatAccess(r, false); ok {
				next.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			next.ServeHTTP(rec, r)
			var rooms []map[string]any
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &rooms) != nil {
				refuse()
				return
			}
			kept := make([]map[string]any, 0, len(rooms))
			for _, room := range rooms {
				if id, _ := room["id"].(string); id != "" && !meet.ChatRoom(id) {
					kept = append(kept, room)
				}
			}
			writeJSON(w, http.StatusOK, kept)
		case p == "/api/rooms" && r.Method == http.MethodPost:
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, todayChatMaxBody))
			if err != nil {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "error": "The request is too large."})
				return
			}
			var in map[string]json.RawMessage
			_ = json.Unmarshal(body, &in)
			_, to := in["chat_to"]
			_, cc := in["chat_cc"]
			if to || cc || in == nil {
				if _, ok := s.chatAccess(r, true); !ok {
					refuse()
					return
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			next.ServeHTTP(w, r)
		case p == "/api/events":
			// One stream of every room: only with the chat read right, and
			// only while it lasts.
			if _, ok := s.chatAccess(r, false); !ok {
				refuse()
				return
			}
			s.watchChatStream(w, r, next)
		case strings.HasPrefix(p, "/api/rooms/") || p == "/observe":
			ref := r.URL.Query().Get("room")
			if p != "/observe" {
				ref, _, _ = strings.Cut(strings.TrimPrefix(p, "/api/rooms/"), "/")
			}
			if !meet.ChatRoom(ref) {
				next.ServeHTTP(w, r)
				return
			}
			write := r.Method != http.MethodGet && r.Method != http.MethodHead && p != "/observe"
			if _, ok := s.chatAccess(r, write); !ok {
				refuse()
				return
			}
			if p == "/observe" {
				s.watchChatStream(w, r, next)
				return
			}
			next.ServeHTTP(w, r)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// chatGuarded: every caller but the owner's own sign-in on this computer —
// a paired device, a foreign Origin, a session of someone else, and a bare
// loopback caller (with the console's login off that includes every agent
// on this computer). The hub's requests keep Meet's own relationship rule
// until its part lands.
func (s *server) chatGuarded(r *http.Request) bool {
	if _, paired := pairedDevice(r); paired {
		return true
	}
	if r.Header.Get("Origin") != "" && checkChatOriginAndHost(r, []string{r.Host}) != nil {
		return true // a foreign page never reads a conversation
	}
	user, via := s.userOf(r)
	switch via {
	case "cloud":
		return false
	case "session":
		_, _, isDevice := splitDeviceSubject(user)
		return isDevice || !hostauth.SameUser(user, currentOSUser())
	}
	return true
}

// chatStreamCheck is how often an open conversation stream asks chatAccess
// again; removing the device ends the stream within it.
var chatStreamCheck = time.Second

// watchChatStream serves a long-lived conversation stream (the room
// WebSocket or the event feed) and ends it as soon as chatAccess no longer
// allows this request to read: the request context is cancelled (the event
// feed returns) and a hijacked connection is closed (the WebSocket ends).
func (s *server) watchChatStream(w http.ResponseWriter, r *http.Request, next http.Handler) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	sw := &streamWriter{ResponseWriter: w, cancel: cancel}
	go func() {
		t := time.NewTicker(chatStreamCheck)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if _, ok := s.chatAccess(r, false); !ok {
					sw.cut()
					return
				}
			}
		}
	}()
	next.ServeHTTP(sw, r.WithContext(ctx))
}

// streamWriter lets watchChatStream end a stream it serves: cut cancels the
// request and closes the connection if the handler took it over.
type streamWriter struct {
	http.ResponseWriter
	cancel context.CancelFunc
	mu     sync.Mutex
	conn   net.Conn
	gone   bool
}

func (s *streamWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *streamWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	c, rw, err := hj.Hijack()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil && s.gone {
		_ = c.Close()
		return nil, nil, errors.New("chat access ended")
	}
	s.conn = c
	return c, rw, err
}

func (s *streamWriter) cut() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gone = true
	s.cancel()
	if s.conn != nil {
		_ = s.conn.Close()
	}
}
