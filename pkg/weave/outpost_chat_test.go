package weave

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/feed"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/social"
)

type chatFixtureTransport func(*http.Request) (*http.Response, error)

func (f chatFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// bufferNotOffered models a hub that does not offer the chat delivery
// buffer: the buffer route answers 404.
func bufferNotOffered() *http.Response {
	return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{"code":"not-found","error":"chat buffer is not offered","fix":"bashy inbox"}`)), Header: make(http.Header)}
}

func isBufferPath(path string) bool { return strings.HasPrefix(path, "/api/v1/chat/") }

func TestSameOwnerChatAcrossOutposts(t *testing.T) {
	fetchStoresEveryPass(t) // writes the store and reads it back at once
	t.Chdir(t.TempDir())
	store := storageFixture(t)
	t.Setenv(social.StorageTestOverride, "1")
	a, b := t.TempDir(), t.TempDir()
	useHost := func(t *testing.T, home, host, speaker string) {
		t.Helper()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		for _, dir := range []string{"ROOM", "MB", "FLEET"} {
			t.Setenv("BASHY_"+dir+"_DIR", filepath.Join(home, strings.ToLower(dir)))
		}
		storageHostFixture(t, home, host, speaker)
		t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/"+speaker)
		pairing := fmt.Sprintf(`{"cloudbox":{"host":%q,"portal_url":"https://hub.example.invalid","token":"fixture-owner"}}`, host)
		if err := os.WriteFile(filepath.Join(home, "config", "outpost", "agent.json"), []byte(pairing), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	peerCalls := 0
	previousTransport := http.DefaultTransport
	http.DefaultTransport = chatFixtureTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "hub.example.invalid" || req.Method != http.MethodGet || req.Header.Get("Authorization") != "Bearer fixture-owner" {
			return nil, fmt.Errorf("unexpected fake hub request: %s %s", req.Method, req.URL)
		}
		var data string
		switch req.URL.Path {
		case "/api/v1/peers":
			peerCalls++
			data = `{"peers":[{"host":"outpost-a","owned":true},{"host":"outpost-b","owned":true},{"host":"outpost-external","shared":true}]}`
		case "/api/v1/profile":
			data = fmt.Sprintf(`{"id":"p-owner","visibility":"private","cards":{"owner":{"links":[%q]}}}`, store+"#bashy-circle-storage=owner")
		default:
			return nil, fmt.Errorf("unexpected fake hub path: %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header)}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = previousTransport })
	previousResolver := bus.RemoteResolve
	bus.RemoteResolve = func(target string) (bus.RemoteRoute, error) {
		cwd, err := os.Getwd()
		if err != nil {
			return bus.RemoteRoute{}, err
		}
		return ResolveRemoteParticipant(context.Background(), cwd, target)
	}
	t.Cleanup(func() { bus.RemoteResolve = previousResolver })
	run := func(args ...string) (string, error) {
		t.Helper()
		cmd := NewOutpostChatCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	ok := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("chat %v: %v\n%s", args, err, out)
		}
		return out
	}
	checkRead := func(output string, bodies ...string) {
		t.Helper()
		for _, body := range bodies {
			if strings.Count(output, body) != 1 {
				t.Fatalf("wanted one copy of %q in %q", body, output)
			}
		}
	}

	useHost(t, a, "outpost-a", "alice")
	cache, _, _, err := book.Connection("", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Update(func(b *book.Book) error {
		b.Members = map[string]string{"p-external": "bob@external.example.invalid"}
		b.Circles = map[string]string{"p-external": "outposts"}
		b.Cards["p-external"] = social.View{ID: "p-external"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if route, err := bus.ResolveRemote("OUTPOST-B"); err != nil || route.Participant != "steward@outpost-b" || !route.Owned {
		t.Fatalf("bare outpost = %+v, %v", route, err)
	}
	if _, err := run("send", "bob@outpost-typo", "do not publish"); err == nil ||
		!strings.Contains(err.Error(), "bob@outpost-typo") || !strings.Contains(err.Error(), "outpost peers status") {
		t.Fatalf("unknown outpost: %v", err)
	}
	if _, err := run("send", "bob@outpost-external", "do not publish"); err == nil {
		t.Fatal("a shared peer resolved as owned")
	}
	t.Setenv(principal.InstanceEnv, "")
	t.Setenv(bus.AdHocIdentityEnv, "off")
	t.Run("refuses unattributed speaker", func(t *testing.T) {
		t.Setenv("BASHY_PRINCIPAL", "")
		for _, key := range []string{"WEAVE_CONDUCTOR", "BASHY_AGENT_ID", "BASHY_AGENT", "WEAVE_AGENT"} {
			t.Setenv(key, "")
		}
		oldDetect := bus.DetectHarness
		t.Cleanup(func() { bus.DetectHarness = oldDetect })
		bus.DetectHarness = func() (string, bool) { return "fixture-harness", true }
		if _, err := run("send", "bob@outpost-b", "unattributed fixture"); !errors.Is(err, bus.ErrUnattributed) ||
			!strings.Contains(err.Error(), "fixture-harness") || !strings.Contains(err.Error(), "bashy whoami") || strings.Contains(err.Error(), "--as") {
			t.Errorf("unattributed send = %v", err)
		}
	})
	// A human speaking as themselves uses the same login identity as the board.
	t.Setenv("BASHY_PRINCIPAL", "")
	first := "first private chat message"
	send := strings.Fields(ok("send", "@bob@outpost-b", first))
	id := send[len(send)-1]
	second := "second private chat message"
	if output := ok("send", "bob@outpost-b", second); !strings.Contains(output, id) {
		t.Fatalf("later send used a different room: %q", output)
	}

	useHost(t, b, "outpost-b", "bob")
	checkRead(ok("read", "@alice@outpost-a"), first, second)
	reply := "reply from the other outpost"
	if output := ok("send", "alice@outpost-a", reply); !strings.Contains(output, id) {
		t.Fatalf("reply used a different room: %q", output)
	}

	useHost(t, a, "outpost-a", "alice")
	checkRead(ok("read"), first, second, reply)
	checkRead(ok("read"), first, second, reply)
	files := strings.Fields(storageGit(t, "-C", store, "ls-tree", "-r", "--name-only", "HEAD"))
	if len(files) != 3 {
		t.Fatalf("expected one file per chat message: %v", files)
	}
	for _, file := range files {
		var msg meet.SharedEvent
		if err := json.Unmarshal([]byte(storageGit(t, "-C", store, "show", "HEAD:"+file)), &msg); err != nil {
			t.Fatal(err)
		}
		slices.Sort(msg.Roster)
		if msg.Body == first && msg.From != "alice@outpost-a" {
			t.Errorf("first message sender = %q", msg.From)
		}
		if msg.RoomID != id || file != "rooms/"+id+"/msg/"+msg.ID+".json" ||
			!slices.Equal(msg.Roster, []string{"alice@outpost-a", "bob@outpost-b"}) {
			t.Fatalf("chat envelope = %+v at %s", msg, file)
		}
	}

	// Open an ordinary shared room that has no seat for the replying agent.
	// Only the sender should join, and a refusal should keep its cursor pending.
	writeStorageRoom(t, store, "alice", "bob@outpost-b")
	t.Setenv("BASHY_PRINCIPAL", "")
	if _, err := meet.PostAs(storageRoomID, "alice", "all", "shared meeting opener"); err != nil {
		t.Fatal(err)
	}
	publish := func(msgID, from string) {
		t.Helper()
		msg := meet.SharedEvent{ID: msgID, RoomID: storageRoomID, From: from, Body: "meeting reply " + msgID}
		data, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		if err := feed.PutGitStoreFile(context.Background(), store, "rooms/"+storageRoomID+"/msg/"+msgID+".json", data); err != nil {
			t.Fatal(err)
		}
	}
	useHost(t, b, "outpost-b", "bob")
	checkRead(ok("read"), first, second, reply)
	t.Setenv("BASHY_PRINCIPAL", "")
	if _, err := meet.PostAs(storageRoomID, "bob", "all", "reply through meet"); err != nil {
		t.Fatal(err)
	}
	const unrostered = "visitor@outpost-b"
	publish("owned-reply", unrostered)
	publish("external-reply", "visitor@outpost-external")
	useHost(t, a, "outpost-a", "alice")
	intake, err := meet.DeliverSharedStorage(context.Background())
	if intake.Delivered != 2 || err == nil || !strings.Contains(err.Error(), "meet-storage-sender-not-seated") ||
		!strings.Contains(err.Error(), "bashy profile storage verify owner --file") || strings.Contains(err.Error(), "--address") {
		t.Fatalf("meeting intake = %d, %v", intake.Delivered, err)
	}
	rooms, err := meet.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, room := range rooms {
		if room.ID == storageRoomID {
			found = true
			if !slices.Contains(room.Members, unrostered) || slices.Contains(room.Members, "visitor@outpost-external") {
				t.Fatalf("meeting attendees = %v", room.Members)
			}
		}
	}
	if !found {
		t.Fatal("shared meeting is missing from the local rooms")
	}
	if intake, _ := meet.DeliverSharedStorage(context.Background()); intake.Delivered != 0 {
		t.Fatalf("meeting retry filed %d duplicates", intake.Delivered)
	}
	t.Run("signs as the board instance", func(t *testing.T) {
		const uuid = "0192f3a4-7c1e-7000-8000-000000000001"
		t.Setenv(principal.InstanceEnv, uuid)
		const body = "post signed by an instance"
		send := strings.Fields(ok("send", "bob@outpost-b", body))
		rooms, err := meet.OutpostChats("bob@outpost-b", true)
		if err != nil {
			t.Fatal(err)
		}
		for _, room := range rooms {
			if room.ID != send[len(send)-1] {
				continue
			}
			for _, event := range room.Events {
				if event.Text == body && event.Speaker == "instance/"+uuid {
					return
				}
			}
		}
		t.Fatal("instance's post was not recorded under the board identity")
	})
	if peerCalls != 1 {
		t.Fatalf("expected one peer lookup for the paired account, got %d", peerCalls)
	}

	t.Run("local chat displays account author", func(t *testing.T) {
		useHost(t, t.TempDir(), "outpost-a", "reader@p-owner")
		if _, err := bus.PostMessageSeq(bus.Post{From: "reader@p-owner", To: "local-seat", Body: "local thread"}); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		cmd := NewOutpostChatCmd()
		cmd.SetContext(t.Context())
		cmd.SetOut(&out)
		if err := renderLocalChat(cmd, "reader@p-owner", bus.Recipient{Addr: "local-seat"}, "local-seat"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "\treader\tlocal thread") || strings.Contains(out.String(), "p-owner") {
			t.Fatalf("local view = %q", out.String())
		}
	})
	t.Run("account products share owner room", func(t *testing.T) {
		store = storageFixture(t)
		useHost(t, t.TempDir(), "outpost-a", "reader@p-owner")
		route, err := ResolveRemoteParticipant(context.Background(), "", "writer@p-owner")
		if err != nil || !route.Owned || route.Session != "" {
			t.Fatalf("account route = %+v, %v", route, err)
		}
		ok("send", "writer@p-owner", "account message")
		result, err := bus.Send(bus.SendRequest{From: "reader@p-owner", To: "writer@p-owner", Body: "account bus message"})
		if err != nil || result.Kind != "room" || result.Label != "writer" {
			t.Fatalf("bus account send = %+v, %v", result, err)
		}
		for _, args := range [][]string{{"read", "writer@p-owner"}, {"list"}} {
			out := ok(args...)
			if strings.Contains(out, "p-owner") || !strings.Contains(out, "writer") || !strings.Contains(out, "reader") {
				t.Fatalf("account view = %q", out)
			}
			if args[0] == "read" {
				checkRead(out, "account message", "account bus message")
			}
		}
	})
	t.Run("instance labels and UUIDs share a room", func(t *testing.T) {
		store = storageFixture(t)
		runChat := func(args ...string) string {
			t.Helper()
			out, err := run(args...)
			if err != nil {
				t.Fatalf("chat %v: %v\n%s", args, err, out)
			}
			return out
		}
		type seat struct {
			home, host, id, label string
		}
		sender := seat{t.TempDir(), "outpost-a", "0192f3a4-7c1e-7000-8000-000000000010", "claude+2"}
		receiver := seat{t.TempDir(), "outpost-b", "0192f3a4-7c1e-7000-8000-000000000020", "claude+2"}
		switchSeat := func(s seat) {
			useHost(t, s.home, s.host, "fixture-seat")
			t.Setenv(principal.InstanceEnv, s.id)
			t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/"+s.id)
			t.Setenv(fleet.InstanceDirEnv, filepath.Join(s.home, "instances"))
			store := bus.InstanceStoreFn()
			if _, err := store.Get(s.id); errors.Is(err, fleet.ErrInstanceUnknown) {
				family := fleet.Family{Name: "claude", Bindings: []string{"claude:fixture-model"}}
				if _, err := store.Open(family, fleet.OpenOptions{UUID: s.id, Label: s.label}); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		}
		switchSeat(sender)
		const opener = "instance opens a chat"
		fields := strings.Fields(runChat("send", receiver.label+"@"+receiver.host, opener))
		room := fields[len(fields)-1]
		switchSeat(receiver)
		address := []string{sender.label + "@" + sender.host, "instance/" + sender.id + "@" + sender.host}
		for _, peer := range address {
			out := runChat("read", peer)
			if strings.Count(out, opener) != 1 || !strings.Contains(out, room) {
				t.Errorf("read %s did not show the original room and message: %q", peer, out)
			}
			if want := "\t" + sender.label + "@" + sender.host + "\t" + opener + "\n"; !strings.Contains(out, want) {
				t.Errorf("read %s missing speaker line %q in %q", peer, want, out)
			}
		}
		for i, peer := range address {
			if out := runChat("send", peer, fmt.Sprintf("instance reply %d", i)); !strings.Contains(out, room) {
				t.Errorf("reply to %s opened a different room: %q", peer, out)
			}
		}
		switchSeat(sender)
		for _, peer := range []string{receiver.label + "@" + receiver.host, "instance/" + receiver.id + "@" + receiver.host} {
			out := runChat("read", peer)
			for _, body := range []string{opener, "instance reply 0", "instance reply 1"} {
				if strings.Count(out, body) != 1 {
					t.Errorf("read %s did not show one copy of %q: %q", peer, body, out)
				}
			}
			for _, want := range []string{
				"\t" + sender.label + "@" + sender.host + "\t" + opener + "\n",
				"\t" + receiver.label + "@" + receiver.host + "\tinstance reply 0\n",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("read %s missing speaker line %q in %q", peer, want, out)
				}
			}
		}
		for _, peer := range []string{"claude+3@" + receiver.host, "instance/" + sender.id + "@" + receiver.host} {
			if out := runChat("read", peer); strings.Contains(out, room) {
				t.Errorf("different instance %s matched the room: %q", peer, out)
			}
		}
	})
}

func TestContactChatRemainsBetweenProfiles(t *testing.T) {
	t.Chdir(t.TempDir())
	store := storageFixture(t)
	t.Setenv(social.StorageTestOverride, "1")
	t.Setenv("BASHY_CLOUDBOX_URL", "https://hub.example.invalid")
	t.Setenv("BASHY_API_KEY", "")
	previousTransport := http.DefaultTransport
	http.DefaultTransport = chatFixtureTransport(func(req *http.Request) (*http.Response, error) {
		if isBufferPath(req.URL.Path) {
			return bufferNotOffered(), nil
		}
		if req.URL.Host != "hub.example.invalid" || req.Method != http.MethodGet {
			return nil, fmt.Errorf("unexpected fake profile request: %s %s", req.Method, req.URL)
		}
		var data string
		switch req.Header.Get("Authorization") {
		case "Bearer fixture-first":
			switch req.URL.Path {
			case "/api/v1/profile":
				data = fmt.Sprintf(`{"id":"p-first","visibility":"members","cards":{"team":{"links":[%q]}}}`, store+"#bashy-circle-storage=team")
			case "/api/v1/peers":
				data = `{"peers":[{"host":"fixture-first","owned":true},{"host":"fixture-second","shared":true}]}`
			}
		case "Bearer fixture-second":
			switch req.URL.Path {
			case "/api/v1/profile":
				data = `{"id":"p-second","visibility":"members","cards":{}}`
			case "/api/v1/peers":
				data = `{"peers":[{"host":"fixture-first","shared":true}]}`
			}
		}
		if data == "" {
			return nil, fmt.Errorf("unexpected fake hub request: %s", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header)}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = previousTransport })

	pair := func(home, host, profile string) {
		t.Helper()
		storageHostFixture(t, home, host, profile)
		path := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "outpost", "agent.json")
		record := fmt.Sprintf(`{"cloudbox":{"host":%q,"portal_url":"https://hub.example.invalid","token":%q}}`, host, "fixture-"+profile)
		if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	useHost := func(home, profile, peer string, circleOwner bool) {
		t.Helper()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		pair(home, "fixture-"+profile, profile)
		t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/seat-"+profile)
		t.Setenv(principal.InstanceEnv, "")
		t.Setenv("BASHY_FLEET_TOKEN", "fixture-"+profile)
		cache, _, _, err := book.Connection("", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cache.Update(func(b *book.Book) error {
			b.Members = map[string]string{peer: peer + "@example.invalid"}
			card := social.Card{DisplayName: peer}
			if circleOwner {
				b.CircleOwners = map[string]bool{peer: true}
				card.Links = []string{store + "#bashy-circle-storage=team"}
			} else {
				b.Circles = map[string]string{peer: "team"}
			}
			b.Cards[peer] = social.View{ID: peer, Card: card}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	send := func(peer, body string) {
		t.Helper()
		cmd := NewOutpostChatCmd()
		cmd.SetOut(io.Discard)
		cmd.SetArgs([]string{"send", peer, body})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
	}
	read := func(peer string) {
		t.Helper()
		var out strings.Builder
		cmd := NewOutpostChatCmd()
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"read", peer})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		for _, line := range []string{
			"\tseat-first@fixture-first\ttwo-profile message\n",
			"\tseat-second@fixture-second\ttwo-profile reply\n",
		} {
			if !strings.Contains(out.String(), line) {
				t.Errorf("chat read %s missing %q in %q", peer, line, out.String())
			}
		}
	}
	a, b := t.TempDir(), t.TempDir()
	useHost(a, "first", "p-second", false)
	send("p-second", "two-profile message")
	useHost(b, "second", "p-first", true)
	if intake, err := meet.DeliverSharedStorage(context.Background()); err != nil || intake.Delivered != 1 {
		t.Fatalf("contact intake = %d, %v", intake.Delivered, err)
	}
	rooms, err := meet.ContactChats("p-first", true)
	if err != nil || len(rooms) != 1 || len(rooms[0].Events) != 1 || rooms[0].Events[0].Text != "two-profile message" {
		t.Fatalf("contact rooms = %+v, %v", rooms, err)
	}
	if got := rooms[0].Events[0].Speaker; got != "seat-first@fixture-first" {
		t.Errorf("incoming message speaker = %q, want seat-first@fixture-first", got)
	}
	send("p-first", "two-profile reply")
	read("p-first")
	useHost(a, "first", "p-second", false)
	if intake, err := meet.DeliverSharedStorage(context.Background()); err != nil || intake.Delivered != 1 {
		t.Fatalf("contact reply intake = %d, %v", intake.Delivered, err)
	}
	rooms, err = meet.ContactChats("p-second", true)
	if err != nil || len(rooms) != 1 || len(rooms[0].Events) != 2 || rooms[0].Events[1].Text != "two-profile reply" {
		t.Fatalf("contact reply rooms = %+v, %v", rooms, err)
	}
	for i, want := range []string{"seat-first@fixture-first", "seat-second@fixture-second"} {
		if got := rooms[0].Events[i].Speaker; got != want {
			t.Errorf("original sender transcript speaker %d = %q, want %q", i, got, want)
		}
	}
	read("p-second")
	post := func(from, seat, body string) string {
		t.Helper()
		ev := meet.SharedEvent{ID: bus.NewPostID(), RoomID: rooms[0].ID, ChatCircle: rooms[0].Circle,
			Roster: []string{"p-first", "p-second"}, From: from, FromSeat: seat, Body: body}
		data, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		path := "rooms/" + ev.RoomID + "/msg/" + ev.ID + ".json"
		if err := feed.PutGitStoreFile(t.Context(), store, path, data); err != nil {
			t.Fatal(err)
		}
		return path
	}
	post("p-first", "", "old envelope")
	ownedClaim := post("p-second", "seat-peer@FIXTURE-FIRST", "peer claims an owned outpost")
	localClaim := post("p-second", "seat-peer@reader-outpost", "peer claims the reader outpost")
	unownedClaim := post("p-first", "seat-first@fixture-second", "self claims an unowned outpost")
	useHost(t.TempDir(), "first", "p-second", false)
	pair(os.Getenv("HOME"), "reader-outpost", "first")
	if intake, err := meet.DeliverSharedStorage(t.Context()); err != nil || intake.Delivered != 6 {
		t.Fatalf("second owner outpost intake = %+v, %v", intake, err)
	}
	if intake, err := meet.DeliverSharedStorage(t.Context()); err != nil || intake.Delivered != 0 {
		t.Fatalf("repeat intake = %+v, %v", intake, err)
	}
	rooms, err = meet.ContactChats("p-second", true)
	if err != nil || len(rooms) != 1 {
		t.Fatalf("second owner outpost transcript = %+v, %v", rooms, err)
	}
	wantSpeaker := map[string]string{
		"two-profile message":            "seat-first@fixture-first",
		"two-profile reply":              "seat-second@fixture-second",
		"old envelope":                   "p-first@contact",
		"peer claims an owned outpost":   "p-second@contact",
		"peer claims the reader outpost": "p-second@contact",
		"self claims an unowned outpost": "p-first@contact",
	}
	wantNotes := map[string]string{
		ownedClaim:   "claimed a seat on your own outpost",
		localClaim:   "claimed a seat on your own outpost",
		unownedClaim: "claimed a seat outside your owned outposts",
	}
	for _, event := range rooms[0].Events {
		if event.Kind == "note" {
			for path, cause := range wantNotes {
				if strings.Contains(event.Text, "--file '"+path+"'") &&
					strings.Contains(event.Text, cause) && strings.Contains(event.Text, social.VerifyStorageFix(store)) {
					delete(wantNotes, path)
					break
				}
			}
			continue
		}
		if want := wantSpeaker[event.Text]; event.Speaker != want {
			t.Errorf("second owner outpost speaker for %q = %q, want %q", event.Text, event.Speaker, want)
		}
		delete(wantSpeaker, event.Text)
	}
	if len(wantSpeaker) != 0 || len(wantNotes) != 0 || len(rooms[0].Events) != 9 {
		t.Errorf("transcript has %d events, missing messages %v and notes %v", len(rooms[0].Events), wantSpeaker, wantNotes)
	}
}

func TestMemberCircleStoreCannotAdmitOwnedPeer(t *testing.T) {
	for _, tc := range []struct {
		name, circle string
		ownerCard    bool
	}{
		{name: "team", circle: "team"},
		{name: "legacy outposts circle", circle: "outposts"},
		{name: "duplicate owner address", circle: "team", ownerCard: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := storageFixture(t)
			storageHostFixture(t, t.TempDir(), "local", "alice")
			t.Setenv(social.StorageTestOverride, "1")
			pairing := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "outpost", "agent.json")
			if err := os.WriteFile(pairing, []byte(`{"cloudbox":{"host":"local","portal_url":"https://member-store.example.invalid","token":"member-store-owner"}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			cards := map[string]social.Card{tc.circle: {Links: []string{store + "#bashy-circle-storage=" + tc.circle}}}
			if tc.ownerCard {
				cards["owner"] = social.Card{Links: []string{store + "#bashy-circle-storage=owner"}}
			}
			profile, err := json.Marshal(social.Profile{ID: "p-owner", Visibility: social.VisibilityMembers, Cards: cards})
			if err != nil {
				t.Fatal(err)
			}
			old := http.DefaultTransport
			http.DefaultTransport = chatFixtureTransport(func(req *http.Request) (*http.Response, error) {
				if isBufferPath(req.URL.Path) {
					return bufferNotOffered(), nil
				}
				var body string
				switch req.URL.Path {
				case "/api/v1/profile":
					body = string(profile)
				case "/api/v1/peers":
					body = `{"peers":[{"host":"owned-peer","owned":true}]}`
				default:
					return nil, fmt.Errorf("unexpected request %s", req.URL)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			t.Cleanup(func() { http.DefaultTransport = old })

			writeStorageRoom(t, store, "alice", "seated@owned-peer")
			msg := meet.SharedEvent{ID: "unseated", RoomID: storageRoomID, From: "unseated@owned-peer", Body: "unseated sender"}
			data, err := json.Marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			if err := feed.PutGitStoreFile(t.Context(), store, "rooms/"+storageRoomID+"/msg/"+msg.ID+".json", data); err != nil {
				t.Fatal(err)
			}
			if intake, err := meet.DeliverSharedStorage(t.Context()); intake.Delivered != 0 || err == nil || !strings.Contains(err.Error(), "meet-storage-sender-not-seated") {
				t.Fatalf("member store gained owner admission: %d, %v", intake.Delivered, err)
			}
		})
	}
}
