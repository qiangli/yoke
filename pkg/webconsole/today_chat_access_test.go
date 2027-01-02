// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
)

const (
	chatAccessToA = "codex-gpt5.4-mini"
	chatAccessToB = "claude-sonnet5"
)

// chatAccessRoom writes one synthetic Meet room (state and transcript).
func chatAccessRoom(t *testing.T, dir string, state map[string]any, events ...map[string]any) {
	t.Helper()
	d := filepath.Join(dir, state["id"].(string))
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	state["schema"] = "bashy-meet-v1"
	b, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(d, "state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range events {
		b, _ := json.Marshal(e)
		lines = append(lines, string(b))
	}
	if err := os.WriteFile(filepath.Join(d, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// chatAccessFixture: the console with its login off (so loopback callers are
// admitted by Meet's own rule), a synthetic group chat room g-one with no
// seated agents (a post starts no agent turn), a private chat, an ordinary
// meeting, and a synthetic team for creating a group.
type chatAccessFixture struct {
	t           *testing.T
	s           *server
	srv         *httptest.Server
	host        string
	meetDir     string
	ownerCookie *http.Cookie
}

// transcript is the synthetic group's transcript as stored.
func (f *chatAccessFixture) transcript() string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.meetDir, "g-one", "transcript.jsonl"))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

func newChatAccessFixture(t *testing.T) *chatAccessFixture {
	t.Helper()
	isolateNeedsStore(t)
	h, s, ownerCookie := newTodayChatTestServer(t)
	if s.requireLogin {
		t.Fatal("fixture must have the console login off")
	}
	fleettest.Ring(t)
	bashyHome := os.Getenv("BASHY_HOME")
	for _, base := range []string{bashyHome, os.Getenv("HOME")} {
		pool := filepath.Join(base, "fleet", "pool")
		if err := os.MkdirAll(pool, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pool, "settings.json"), []byte(`{"bindings":["`+chatAccessToA+`","`+chatAccessToB+`"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "BASHY_INSTANCE", "WEAVE_AGENT", "WEAVE_STORY"} {
		t.Setenv(key, "")
	}
	dir := t.TempDir()
	t.Setenv("BASHY_MEET_DIR", dir)
	owner := currentOSUser()
	ts := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	chatAccessRoom(t, dir, map[string]any{"id": "g-one", "topic": "Synthetic group", "participants": []string{},
		"chat_to": []string{chatAccessToA, chatAccessToB}, "human": owner, "initiator": owner, "status": "open", "created": ts},
		map[string]any{"speaker": owner, "kind": "human", "text": "GROUP_SECRET_QUESTION", "ts": ts})
	chatAccessRoom(t, dir, map[string]any{"id": "dm-one", "name": "dm-" + owner + "-assistant", "permanent": true,
		"dm_role": "assistant", "human": owner, "initiator": owner, "status": "open", "created": ts},
		map[string]any{"speaker": owner, "kind": "human", "text": "DIRECT_SECRET_QUESTION", "ts": ts})
	chatAccessRoom(t, dir, map[string]any{"id": "m-one", "topic": "Ordinary meeting", "participants": []string{},
		"human": owner, "initiator": owner, "status": "open", "created": ts},
		map[string]any{"speaker": owner, "kind": "human", "text": "MEETING_LINE", "ts": ts})
	if s.pairing == nil {
		s.pairing = newPairStore(filepath.Join(t.TempDir(), "pair.json"))
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &chatAccessFixture{t: t, s: s, srv: srv, host: strings.TrimPrefix(srv.URL, "http://"), meetDir: dir, ownerCookie: ownerCookie}
}

func (f *chatAccessFixture) device(id, principal string, scopes []string) *http.Cookie {
	f.t.Helper()
	if err := f.s.pairing.mutate(func(st *pairState) error {
		now := time.Now()
		if st.Grant == nil {
			st.Grant = &grant{ID: "g1", Issued: now, Expires: now.Add(time.Hour)}
		}
		st.Devices = append(st.Devices, device{ID: id, Grant: st.Grant.ID, Scope: scopes, Principal: principal, Issued: now, Expires: now.Add(time.Hour)})
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	tok, err := f.s.sessions.Mint(deviceSubject(currentOSUser(), id))
	if err != nil {
		f.t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookie, Value: tok}
}

func (f *chatAccessFixture) header(cookie *http.Cookie, mutate func(http.Header)) http.Header {
	h := http.Header{}
	h.Set("Origin", "http://"+f.host)
	if cookie != nil {
		h.Set("Cookie", cookie.String())
	}
	if mutate != nil {
		mutate(h)
	}
	return h
}

type chatAccessReply struct {
	code int
	body string
}

// do sends one request; a stream is read for a short moment only.
func (f *chatAccessFixture) do(method, path, body string, cookie *http.Cookie, mutate func(http.Header)) chatAccessReply {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, f.srv.URL+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header = f.header(cookie, mutate)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return chatAccessReply{code: resp.StatusCode, body: "(stream)"}
	}
	b, _ := io.ReadAll(resp.Body)
	return chatAccessReply{code: resp.StatusCode, body: string(b)}
}

// observe dials the room WebSocket; the error carries the refusal.
func (f *chatAccessFixture) observe(ref string, cookie *http.Cookie, mutate func(http.Header)) (*websocket.Conn, int, error) {
	f.t.Helper()
	d := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	c, resp, err := d.Dial("ws://"+f.host+"/meet/observe?room="+ref, f.header(cookie, mutate))
	code := 0
	if resp != nil {
		code = resp.StatusCode
	}
	return c, code, err
}

// events opens the event stream and returns a channel that is closed when it
// ends, and a channel of the data lines it delivers.
func (f *chatAccessFixture) events(cookie *http.Cookie) (int, <-chan struct{}, <-chan string, func()) {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, f.srv.URL+"/meet/api/events", nil)
	req.Header = f.header(cookie, nil)
	resp, err := f.srv.Client().Do(req)
	if err != nil {
		cancel()
		f.t.Fatalf("events: %v", err)
	}
	ended := make(chan struct{})
	lines := make(chan string, 64)
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		close(ended)
		return resp.StatusCode, ended, lines, cancel
	}
	go func() {
		defer close(ended)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "data:") {
				select {
				case lines <- sc.Text():
				default:
				}
			}
		}
	}()
	return resp.StatusCode, ended, lines, cancel
}

var chatAccessSecrets = []string{"GROUP_SECRET_QUESTION", "DIRECT_SECRET_QUESTION", "Synthetic group", "g-one", "dm-one"}

func chatAccessLeaks(body string) bool {
	for _, s := range chatAccessSecrets {
		if strings.Contains(body, s) {
			return true
		}
	}
	return false
}

// One access decision for chat rooms: every caller but the owner's own
// sign-in needs the conversation decision for a chat room, its post, a
// group create, the room list and the event stream — a device with only the
// meet right, a device of another person, a relayed phone, a foreign Origin,
// another person's session and a bare loopback caller (an agent, with the
// console login off) are refused. Ordinary meetings keep their own rule.
func TestChatRoomAccessRefusals(t *testing.T) {
	f := newChatAccessFixture(t)
	full := append(append([]string{"today"}, defaultDeviceScope...), scopeTodayChatRead, scopeTodayChatWrite)
	rw := f.device("dev-rw", "", full)
	other, err := f.s.sessions.Mint("mallory")
	if err != nil {
		t.Fatal(err)
	}
	callers := []struct {
		name   string
		cookie *http.Cookie
		mutate func(http.Header)
	}{
		{"device with only the meet right", f.device("dev-meet", "", append([]string{}, defaultDeviceScope...)), nil},
		{"device of another person", f.device("dev-mallory", "mallory", full), nil},
		{"relayed phone", rw, func(h http.Header) { h.Set("X-Forwarded-For", "203.0.113.9") }},
		{"foreign Origin", rw, func(h http.Header) { h.Set("Origin", "https://elsewhere.example") }},
		{"another person's session", &http.Cookie{Name: sessionCookie, Value: other}, nil},
		{"loopback agent", nil, nil},
	}
	actions := []struct{ name, method, path, body string }{
		{"room list", "GET", "/meet/api/rooms", ""},
		{"read group", "GET", "/meet/api/rooms/g-one", ""},
		{"read direct", "GET", "/meet/api/rooms/dm-one", ""},
		{"post", "POST", "/meet/api/rooms/g-one/post", `{"text":"REFUSED_POST"}`},
		{"create", "POST", "/meet/api/rooms", `{"topic":"refused","chat_to":["` + chatAccessToA + `","` + chatAccessToB + `"]}`},
		{"events", "GET", "/meet/api/events", ""},
	}
	for _, c := range callers {
		for _, a := range actions {
			got := f.do(a.method, a.path, a.body, c.cookie, c.mutate)
			if a.name == "room list" && got.code == http.StatusOK {
				// A caller with Meet's own access keeps its meetings, never a chat room.
				if chatAccessLeaks(got.body) {
					t.Errorf("%s: room list shows a chat room: %s", c.name, got.body)
				}
				continue
			}
			if got.code < 400 || chatAccessLeaks(got.body) {
				t.Errorf("%s: %s = %d %s", c.name, a.name, got.code, got.body)
			}
		}
		if conn, code, err := f.observe("g-one", c.cookie, c.mutate); err == nil {
			conn.Close()
			t.Errorf("%s: observe opened a chat room stream", c.name)
		} else if code == http.StatusSwitchingProtocols {
			t.Errorf("%s: observe upgraded: %v", c.name, err)
		}
	}
	// Nothing refused reached the room.
	if strings.Contains(f.transcript(), "REFUSED_POST") {
		t.Fatalf("a refused post reached the room: %s", f.transcript())
	}
	if got := f.do("GET", "/meet/api/rooms/g-one", "", f.ownerCookie, nil); got.code != http.StatusOK || !strings.Contains(got.body, "Synthetic group") {
		t.Fatalf("owner room = %d %s", got.code, got.body)
	}

	// Ordinary meetings keep their rule: the meet right reads and lists one,
	// and a bare loopback caller still reaches it.
	meetOnly := f.device("dev-meet-2", "", append([]string{}, defaultDeviceScope...))
	for _, c := range []*http.Cookie{meetOnly, nil} {
		if got := f.do("GET", "/meet/api/rooms/m-one", "", c, nil); got.code != http.StatusOK || !strings.Contains(got.body, "Ordinary meeting") {
			t.Fatalf("ordinary meeting read = %d %s", got.code, got.body)
		}
		if got := f.do("GET", "/meet/api/rooms", "", c, nil); got.code != http.StatusOK || !strings.Contains(got.body, "m-one") {
			t.Fatalf("ordinary meeting list = %d %s", got.code, got.body)
		}
	}
}

// The owner's own sign-in on this computer (console login off) keeps every
// chat route; a paired device with read and write creates, posts and
// observes in a synthetic group. Removing the device ends its open room
// stream and its open event stream, a reconnect is refused, and the owner's
// streams stay open.
func TestChatRoomAccessOwnerAndDeviceRemoval(t *testing.T) {
	f := newChatAccessFixture(t)
	create := `{"topic":"made up","chat_to":["` + chatAccessToA + `","` + chatAccessToB + `"]}`

	// The owner on this computer, signed in.
	for _, a := range []struct{ method, path, body, want string }{
		{"GET", "/meet/api/rooms", "", "g-one"},
		{"GET", "/meet/api/rooms/g-one", "", "Synthetic group"},
		{"POST", "/meet/api/rooms/g-one/post", `{"text":"OWNER_POST"}`, "OWNER_POST"},
		{"POST", "/meet/api/rooms", create, chatAccessToA},
	} {
		if got := f.do(a.method, a.path, a.body, f.ownerCookie, nil); got.code != http.StatusOK || !strings.Contains(got.body, a.want) {
			t.Fatalf("owner %s %s = %d %s", a.method, a.path, got.code, got.body)
		}
	}
	ownerWS, code, err := f.observe("g-one", f.ownerCookie, nil)
	if err != nil {
		t.Fatalf("owner observe = %d %v", code, err)
	}
	defer ownerWS.Close()
	code, ownerEnded, ownerLines, stopOwner := f.events(f.ownerCookie)
	defer stopOwner()
	if code != http.StatusOK {
		t.Fatalf("owner events = %d", code)
	}

	// A paired device with read and write.
	full := append(append([]string{"today"}, defaultDeviceScope...), scopeTodayChatRead, scopeTodayChatWrite)
	dev := f.device("dev-rw", "", full)
	if got := f.do("POST", "/meet/api/rooms", create, dev, nil); got.code != http.StatusOK || !strings.Contains(got.body, chatAccessToB) {
		t.Fatalf("device create = %d %s", got.code, got.body)
	}
	if got := f.do("POST", "/meet/api/rooms/g-one/post", `{"text":"DEVICE_POST"}`, dev, nil); got.code != http.StatusOK || !strings.Contains(got.body, "DEVICE_POST") {
		t.Fatalf("device post = %d %s", got.code, got.body)
	}
	if got := f.do("GET", "/meet/api/rooms/g-one", "", dev, nil); got.code != http.StatusOK || !strings.Contains(got.body, "Synthetic group") {
		t.Fatalf("device read = %d %s", got.code, got.body)
	}
	if !strings.Contains(f.transcript(), "DEVICE_POST") {
		t.Fatalf("the device's post is not in the room: %s", f.transcript())
	}
	devWS, code, err := f.observe("g-one", dev, nil)
	if err != nil {
		t.Fatalf("device observe = %d %v", code, err)
	}
	defer devWS.Close()
	code, devEnded, _, stopDev := f.events(dev)
	defer stopDev()
	if code != http.StatusOK {
		t.Fatalf("device events = %d", code)
	}
	devClosed := make(chan struct{})
	go func() {
		defer close(devClosed)
		for {
			if _, _, err := devWS.ReadMessage(); err != nil {
				return
			}
		}
	}()
	ownerMsgs := make(chan string, 64)
	ownerClosed := make(chan struct{})
	go func() {
		defer close(ownerClosed)
		for {
			_, m, err := ownerWS.ReadMessage()
			if err != nil {
				return
			}
			select {
			case ownerMsgs <- string(m):
			default:
			}
		}
	}()

	// Remove the device.
	if ok, err := f.s.pairing.revoke("dev-rw"); err != nil || !ok {
		t.Fatalf("revoke = %v %v", ok, err)
	}
	wait := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not end after the device was removed", what)
		}
	}
	wait(devClosed, "the device's room stream")
	wait(devEnded, "the device's event stream")
	if _, code, err := f.observe("g-one", dev, nil); err == nil || code == http.StatusSwitchingProtocols {
		t.Fatalf("device reconnect to the room stream = %d %v", code, err)
	}
	if code, _, _, stop := f.events(dev); code == http.StatusOK {
		stop()
		t.Fatal("device reconnect to the event stream was allowed")
	}
	if got := f.do("GET", "/meet/api/rooms/g-one", "", dev, nil); got.code < 400 {
		t.Fatalf("removed device read = %d %s", got.code, got.body)
	}

	// The owner's streams are still open and still deliver.
	select {
	case <-ownerClosed:
		t.Fatal("the owner's room stream ended")
	case <-ownerEnded:
		t.Fatal("the owner's event stream ended")
	default:
	}
	if got := f.do("POST", "/meet/api/rooms/g-one/post", `{"text":"OWNER_AFTER"}`, f.ownerCookie, nil); got.code != http.StatusOK {
		t.Fatalf("owner post after removal = %d %s", got.code, got.body)
	}
	room.Record("note", "tester", "", "", "OWNER_EVENT_AFTER")
	deadline := time.After(5 * time.Second)
	for seenRoom, seenEvent := false, false; !seenRoom || !seenEvent; {
		select {
		case m := <-ownerMsgs:
			seenRoom = seenRoom || strings.Contains(m, "OWNER_AFTER")
		case l := <-ownerLines:
			seenEvent = seenEvent || strings.Contains(l, "OWNER_EVENT_AFTER")
		case <-ownerClosed:
			t.Fatal("the owner's room stream ended")
		case <-ownerEnded:
			t.Fatal("the owner's event stream ended")
		case <-deadline:
			t.Fatalf("owner streams after removal: room=%v events=%v", seenRoom, seenEvent)
		}
	}
}

// roomCount is how many rooms the Meet folder holds.
func (f *chatAccessFixture) roomCount() int {
	f.t.Helper()
	entries, err := os.ReadDir(f.meetDir)
	if err != nil {
		f.t.Fatal(err)
	}
	return len(entries)
}

// A group create is recognised in every spelling Meet's own create accepts:
// the keys in another letter case, and a key given twice in two spellings.
func TestChatRoomCreateKeySpellings(t *testing.T) {
	f := newChatAccessFixture(t)
	meetOnly := f.device("dev-meet", "", append([]string{}, defaultDeviceScope...))
	to := `["` + chatAccessToA + `","` + chatAccessToB + `"]`
	bodies := []string{
		`{"topic":"spelled","Chat_To":` + to + `}`,
		`{"topic":"spelled","CHAT_CC":` + to + `}`,
		`{"topic":"spelled","chat_to":null,"Chat_To":` + to + `}`,
		`{"topic":"spelled","CHAT_TO":` + to + `,"chat_cc":null}`,
		`{"topic":"spelled","chat_to":` + to + `} trailing`,
	}
	for _, c := range []struct {
		name   string
		cookie *http.Cookie
	}{{"device with only the meet right", meetOnly}, {"loopback agent", nil}} {
		for _, b := range bodies {
			before := f.roomCount()
			got := f.do("POST", "/meet/api/rooms", b, c.cookie, nil)
			if got.code != http.StatusForbidden || f.roomCount() != before {
				t.Errorf("%s: create %s = %d %s (rooms %d -> %d)", c.name, b, got.code, got.body, before, f.roomCount())
			}
		}
	}
	// The owner's sign-in still opens a group with another spelling.
	if got := f.do("POST", "/meet/api/rooms", bodies[0], f.ownerCookie, nil); got.code != http.StatusOK || !strings.Contains(got.body, chatAccessToB) {
		t.Fatalf("owner create = %d %s", got.code, got.body)
	}
}

// The guard names the room exactly as Meet's router does: one segment of the
// escaped path, unescaped once.
func TestChatRoomEscapedRoomNames(t *testing.T) {
	f := newChatAccessFixture(t)
	meetOnly := f.device("dev-meet", "", append([]string{}, defaultDeviceScope...))
	for _, c := range []struct {
		name   string
		cookie *http.Cookie
	}{{"device with only the meet right", meetOnly}, {"loopback agent", nil}} {
		for _, p := range []string{
			"/meet/api/rooms/g%2Done",
			"/meet/api/rooms/m-one%2F..%2Fg-one",
			"/meet/api/rooms/m-one%2Fg-one",
			"/meet/api/rooms/%2E%2E%2Fg-one",
			"/meet/api/rooms/%2E%2E",
			"/meet/api/rooms/m-one%2F",
			"/meet/api/rooms/g%2Done/brief",
		} {
			if got := f.do("GET", p, "", c.cookie, nil); got.code == http.StatusOK || chatAccessLeaks(got.body) {
				t.Errorf("%s: GET %s = %d %s", c.name, p, got.code, got.body)
			}
		}
		for _, p := range []string{"/meet/api/rooms/g%2Done/post", "/meet/api/rooms/m-one%2F..%2Fg-one/post", "/meet/api/rooms/%2E%2E%2Fg-one/post"} {
			if got := f.do("POST", p, `{"text":"REFUSED_POST"}`, c.cookie, nil); got.code < 400 {
				t.Errorf("%s: POST %s = %d %s", c.name, p, got.code, got.body)
			}
		}
		// An escaped name of an ordinary meeting still reads it.
		if got := f.do("GET", "/meet/api/rooms/m%2Done", "", c.cookie, nil); got.code != http.StatusOK || !strings.Contains(got.body, "Ordinary meeting") {
			t.Errorf("%s: escaped ordinary meeting = %d %s", c.name, got.code, got.body)
		}
	}
	if strings.Contains(f.transcript(), "REFUSED_POST") {
		t.Fatalf("a refused post reached the room: %s", f.transcript())
	}
}

// A device with the chat read right but not the write right reads, lists and
// watches a group, but can neither open a group nor post in one.
func TestChatRoomAccessReadOnlyDevice(t *testing.T) {
	f := newChatAccessFixture(t)
	dev := f.device("dev-ro", "", append(append([]string{"today"}, defaultDeviceScope...), scopeTodayChatRead))
	if got := f.do("GET", "/meet/api/rooms", "", dev, nil); got.code != http.StatusOK || !strings.Contains(got.body, "g-one") {
		t.Fatalf("read-only device list = %d %s", got.code, got.body)
	}
	if got := f.do("GET", "/meet/api/rooms/g-one", "", dev, nil); got.code != http.StatusOK || !strings.Contains(got.body, "Synthetic group") {
		t.Fatalf("read-only device read = %d %s", got.code, got.body)
	}
	ws, code, err := f.observe("g-one", dev, nil)
	if err != nil {
		t.Fatalf("read-only device observe = %d %v", code, err)
	}
	ws.Close()
	before, rooms := f.transcript(), f.roomCount()
	if got := f.do("POST", "/meet/api/rooms/g-one/post", `{"text":"READONLY_POST"}`, dev, nil); got.code != http.StatusForbidden {
		t.Fatalf("read-only device post = %d %s", got.code, got.body)
	}
	create := `{"topic":"refused","chat_to":["` + chatAccessToA + `","` + chatAccessToB + `"]}`
	if got := f.do("POST", "/meet/api/rooms", create, dev, nil); got.code != http.StatusForbidden {
		t.Fatalf("read-only device create = %d %s", got.code, got.body)
	}
	if f.transcript() != before || f.roomCount() != rooms {
		t.Fatalf("a read-only device changed the rooms: %s", f.transcript())
	}
}

// Private chats on the same mount take the same decision: a device of the
// owner needs the chat rights, a device paired for another person keeps its
// own chats only, and a foreign page, another person's session, a relayed
// phone and a bare loopback caller get nothing. Removing a device ends its
// open private chat stream.
func TestChatPrivateChatAccess(t *testing.T) {
	f := newChatAccessFixture(t)
	restore := meet.RelayDMInvokeForTest(func(_ context.Context, opt chat.Options, _ chat.Runner) (chat.Result, error) {
		return chat.Result{Output: "synthetic answer"}, nil
	})
	t.Cleanup(restore)
	dm := "/meet/api/dms/" + chatAccessToA
	if got := f.do("POST", dm+"/messages", `{"text":"DM_SECRET_LINE"}`, f.ownerCookie, nil); got.code != http.StatusAccepted {
		t.Fatalf("owner dm post = %d %s", got.code, got.body)
	}
	readDM := func(cookie *http.Cookie, want string) chatAccessReply {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			got := f.do("GET", dm, "", cookie, nil)
			if strings.Contains(got.body, want) || time.Now().After(deadline) {
				return got
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if got := readDM(f.ownerCookie, "DM_SECRET_LINE"); got.code != http.StatusOK || !strings.Contains(got.body, "DM_SECRET_LINE") {
		t.Fatalf("owner dm read = %d %s", got.code, got.body)
	}
	// The owner's device writes in the owner's own private chat.
	full := append(append([]string{"today"}, defaultDeviceScope...), scopeTodayChatRead, scopeTodayChatWrite)
	rw := f.device("dev-rw", "", full)
	if got := f.do("POST", dm+"/messages", `{"text":"DM_DEVICE_SECRET"}`, rw, nil); got.code != http.StatusAccepted {
		t.Fatalf("device dm post = %d %s", got.code, got.body)
	}
	if got := readDM(rw, "DM_DEVICE_SECRET"); got.code != http.StatusOK || !strings.Contains(got.body, "DM_DEVICE_SECRET") {
		t.Fatalf("device dm read = %d %s", got.code, got.body)
	}
	other, err := f.s.sessions.Mint("mallory")
	if err != nil {
		t.Fatal(err)
	}
	observeDM := func(cookie *http.Cookie, mutate func(http.Header)) (*websocket.Conn, int, error) {
		d := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
		c, resp, err := d.Dial("ws://"+f.host+"/meet/observe-dm?agent="+chatAccessToA, f.header(cookie, mutate))
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		return c, code, err
	}
	refused := []struct {
		name   string
		cookie *http.Cookie
		mutate func(http.Header)
	}{
		{"device with only the meet right", f.device("dev-meet", "", append([]string{}, defaultDeviceScope...)), nil},
		{"relayed phone", rw, func(h http.Header) { h.Set("X-Forwarded-For", "203.0.113.9") }},
		{"foreign Origin", rw, func(h http.Header) { h.Set("Origin", "https://elsewhere.example") }},
		{"another person's session", &http.Cookie{Name: sessionCookie, Value: other}, nil},
		{"loopback agent", nil, nil},
	}
	for _, c := range refused {
		for _, a := range []struct{ method, path, body string }{
			{"GET", "/meet/api/dms", ""},
			{"POST", "/meet/api/dms", `{"agent":"` + chatAccessToB + `"}`},
			{"GET", dm, ""},
			{"POST", dm + "/messages", `{"text":"REFUSED_DM"}`},
			{"POST", dm + "/work", `{"text":"REFUSED_WORK"}`},
			{"POST", dm + "/recall", `{"ts":"2026-01-01T00:00:00Z"}`},
			{"GET", dm + "/console", ""},
		} {
			got := f.do(a.method, a.path, a.body, c.cookie, c.mutate)
			if got.code != http.StatusForbidden || !strings.Contains(got.body, "permission for chat") || strings.Contains(got.body, "DM_SECRET_LINE") || strings.Contains(got.body, "DM_DEVICE_SECRET") {
				t.Errorf("%s: %s %s = %d %s", c.name, a.method, a.path, got.code, got.body)
			}
		}
		if conn, code, err := observeDM(c.cookie, c.mutate); err == nil {
			conn.Close()
			t.Errorf("%s: observe-dm opened", c.name)
		} else if code == http.StatusSwitchingProtocols {
			t.Errorf("%s: observe-dm upgraded: %v", c.name, err)
		}
	}
	for _, c := range []*http.Cookie{f.ownerCookie, rw} {
		if got := readDM(c, "REFUSED_"); strings.Contains(got.body, "REFUSED_") {
			t.Fatalf("a refused message reached a chat: %s", got.body)
		}
	}

	// A device paired for another person keeps its own private chats only.
	guest := f.device("dev-guest", "guest", append([]string{}, defaultDeviceScope...))
	if got := f.do("GET", dm, "", guest, nil); got.code != http.StatusOK || strings.Contains(got.body, "DM_SECRET_LINE") || strings.Contains(got.body, "DM_DEVICE_SECRET") {
		t.Fatalf("guest device dm = %d %s", got.code, got.body)
	}
	if got := f.do("POST", dm+"/messages", `{"text":"GUEST_LINE"}`, guest, nil); got.code != http.StatusAccepted {
		t.Fatalf("guest device dm post = %d %s", got.code, got.body)
	}
	for _, c := range []*http.Cookie{f.ownerCookie, rw} {
		if got := readDM(c, "GUEST_LINE"); strings.Contains(got.body, "GUEST_LINE") {
			t.Fatalf("the guest's message reached the owner's chat: %s", got.body)
		}
	}

	// The owner's device with read only reads but does not write; with both
	// rights it writes and watches, until it is removed.
	ro := f.device("dev-ro", "", append(append([]string{"today"}, defaultDeviceScope...), scopeTodayChatRead))
	if got := readDM(ro, "DM_DEVICE_SECRET"); got.code != http.StatusOK || !strings.Contains(got.body, "DM_DEVICE_SECRET") {
		t.Fatalf("read-only device dm = %d %s", got.code, got.body)
	}
	if got := f.do("POST", dm+"/messages", `{"text":"REFUSED_RO"}`, ro, nil); got.code != http.StatusForbidden {
		t.Fatalf("read-only device dm post = %d %s", got.code, got.body)
	}
	for _, c := range []*http.Cookie{rw, f.ownerCookie} {
		if got := f.do("GET", "/meet/api/dms", "", c, nil); got.code != http.StatusOK || !strings.Contains(got.body, chatAccessToA) {
			t.Fatalf("dm list = %d %s", got.code, got.body)
		}
	}
	devWS, code, err := observeDM(rw, nil)
	if err != nil {
		t.Fatalf("device observe-dm = %d %v", code, err)
	}
	defer devWS.Close()
	guestWS, code, err := observeDM(guest, nil)
	if err != nil {
		t.Fatalf("guest observe-dm = %d %v", code, err)
	}
	defer guestWS.Close()
	ownerWS, code, err := observeDM(f.ownerCookie, nil)
	if err != nil {
		t.Fatalf("owner observe-dm = %d %v", code, err)
	}
	defer ownerWS.Close()
	closed := func(c *websocket.Conn) <-chan struct{} {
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
	devClosed, guestClosed, ownerClosed := closed(devWS), closed(guestWS), closed(ownerWS)
	for _, id := range []string{"dev-rw", "dev-guest"} {
		if ok, err := f.s.pairing.revoke(id); err != nil || !ok {
			t.Fatalf("revoke %s = %v %v", id, ok, err)
		}
	}
	for what, ch := range map[string]<-chan struct{}{"device": devClosed, "guest device": guestClosed} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("the %s's private chat stream did not end after removal", what)
		}
	}
	if _, code, err := observeDM(rw, nil); err == nil || code == http.StatusSwitchingProtocols {
		t.Fatalf("removed device observe-dm = %d %v", code, err)
	}
	select {
	case <-ownerClosed:
		t.Fatal("the owner's private chat stream ended")
	default:
	}
}
