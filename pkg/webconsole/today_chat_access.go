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
	"net/url"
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
// An agent's terminal output has its own decision, consoleAccess.
func (s *server) chatAccess(r *http.Request, write bool) (string, bool) {
	if coopauth.ArrivedViaCloud(r) {
		return "", false // the hub's signed-in owner goes here later.
	}
	if !s.chatOriginOK(r) {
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
		if consoleRoute(r, mount) {
			// An agent's terminal output is not a conversation: it has its
			// own decision for every caller, the owner's sign-in included,
			// and for the hub too.
			if !s.consoleAccess(r) {
				writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "This device does not have permission for the terminal."})
				return
			}
			s.watchStream(w, r, next, func() bool { return s.consoleAccess(r) })
			return
		}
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
			// Read the body the way Meet's create reads it (the same tags into
			// a struct, so any letter case of a key counts and the last
			// spelling wins); an unreadable body needs the decision too.
			var in struct {
				ChatTo json.RawMessage `json:"chat_to"`
				ChatCc json.RawMessage `json:"chat_cc"`
			}
			err = json.NewDecoder(bytes.NewReader(body)).Decode(&in)
			if err != nil && !errors.Is(err, io.EOF) || in.ChatTo != nil || in.ChatCc != nil {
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
			ref, ok := r.URL.Query().Get("room"), true
			if p != "/observe" {
				ref, ok = mountedSegment(r, mount, "/api/rooms/")
			}
			if ok && !meet.ChatRoom(ref) {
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
		case p == "/api/dms" || strings.HasPrefix(p, "/api/dms/") || p == "/observe-dm":
			// Private chats: every one is a conversation. A device paired for
			// another person keeps its own chats (Meet names it by that
			// person), everyone else needs the decision.
			stream := p == "/observe-dm"
			write := r.Method != http.MethodGet && r.Method != http.MethodHead && !stream
			allowed := func() bool { _, ok := s.chatAccess(r, false); return ok }
			if d, paired := pairedDevice(r); paired && d.Principal != "" && !hostauth.SameUser(d.Principal, currentOSUser()) {
				if !s.chatOriginOK(r) || phoneForwarded(r) || !s.deviceLive(r) {
					refuse()
					return
				}
				allowed = func() bool { return s.deviceLive(r) }
			} else if _, ok := s.chatAccess(r, write); !ok {
				refuse()
				return
			}
			if stream {
				s.watchStream(w, r, next, allowed)
				return
			}
			next.ServeHTTP(w, r)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// consoleRoute: the request is for Meet's mirrored terminal, GET
// /api/dms/{agent}/console, matched segment by segment on the escaped path
// below the mount as Meet's router matches it (each segment unescaped once).
// The unescaped path is checked too, so a spelling that the two read
// differently still counts as the terminal.
func consoleRoute(r *http.Request, mount string) bool {
	p := strings.TrimPrefix(r.URL.Path, mount)
	if strings.HasPrefix(p, "/api/dms/") && strings.HasSuffix(p, "/console") {
		return true
	}
	agent, ok := mountedSegment(r, mount, "/api/dms/")
	if !ok || agent == "" {
		return false
	}
	u := url.URL{Path: p}
	if r.URL.RawPath != "" {
		u.RawPath = strings.TrimPrefix(r.URL.RawPath, mount)
	}
	parts := strings.Split(u.EscapedPath(), "/")
	if len(parts) != 5 {
		return false
	}
	tail, err := url.PathUnescape(parts[4])
	return err != nil || tail == "console"
}

// consoleAccess is the one decision "may this request watch an agent's
// terminal output" (Meet's console streams whatever seat it is given and
// leaves this to its caller):
//
//   - The owner signed in on this computer.
//   - The owner's directly paired device that may read the owner's chats
//     (chatAccess) and, on its live pairing record, holds the separate
//     terminal permission Today's terminal asks for.
//   - Nobody else: no device of another person, no relayed phone, no foreign
//     page, no bare loopback caller, and nothing through the hub.
func (s *server) consoleAccess(r *http.Request) bool {
	if coopauth.ArrivedViaCloud(r) {
		return false
	}
	if _, ok := s.chatAccess(r, false); !ok {
		return false
	}
	user, _ := s.userOf(r)
	_, id, isDevice := splitDeviceSubject(user)
	if _, paired := pairedDevice(r); !isDevice {
		return !paired
	}
	st, err := s.pairing.load()
	if err != nil {
		return false
	}
	d, live := st.findDevice(id, time.Now())
	return live && d.Peer == nil && s.scopeAllows(d.Scope, "/api/today/terminal")
}

// mountedSegment is the one path segment after prefix exactly as Meet's
// router binds it to {ref}: the segment of the escaped path below the mount,
// unescaped once. ok is false when there is none or it does not unescape.
func mountedSegment(r *http.Request, mount, prefix string) (string, bool) {
	u := url.URL{Path: strings.TrimPrefix(r.URL.Path, mount)}
	if r.URL.RawPath != "" {
		u.RawPath = strings.TrimPrefix(r.URL.RawPath, mount)
	}
	rest, found := strings.CutPrefix(u.EscapedPath(), prefix)
	if !found {
		return "", false
	}
	seg, _, _ := strings.Cut(rest, "/")
	ref, err := url.PathUnescape(seg)
	if err != nil || strings.TrimSpace(ref) == "" {
		return "", false
	}
	return ref, true
}

// chatOriginOK: the request names this console as its Host and comes from
// its own page (or from no page at all).
func (s *server) chatOriginOK(r *http.Request) bool {
	return s.consoleHostAllowed(r) && checkChatOriginAndHost(r, []string{r.Host}) == nil && isSameOrigin(r)
}

// deviceLive reads the pairing record again: the request's device is still
// paired and its grant has not ended.
func (s *server) deviceLive(r *http.Request) bool {
	user, _ := s.userOf(r)
	_, id, isDevice := splitDeviceSubject(user)
	if !isDevice || s.pairing == nil {
		return false
	}
	st, err := s.pairing.load()
	if err != nil {
		return false
	}
	_, live := st.findDevice(id, time.Now())
	return live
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
	s.watchStream(w, r, next, func() bool { _, ok := s.chatAccess(r, false); return ok })
}

// watchStream serves a long-lived stream and ends it as soon as allowed
// reports false.
func (s *server) watchStream(w http.ResponseWriter, r *http.Request, next http.Handler, allowed func() bool) {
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
				if !allowed() {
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
