package weave

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/feed"
	"github.com/qiangli/yoke/pkg/feed/gitstore"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/social"
)

const storageRoomID = "shared-room-fixture"

func storageGit(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command(gitstore.Bin(), args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func storageFixture(t *testing.T) string {
	t.Helper()
	// The store runs the git bashy provisions, so the fixture does too. A
	// host with no git is a venue defect, not a reason to skip.
	if out, err := exec.Command(gitstore.Bin(), "--version").CombinedOutput(); err != nil {
		t.Fatalf("no usable git for the store (%s): %v\n%s", gitstore.Bin(), err, out)
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "Room fixture")
	t.Setenv("GIT_AUTHOR_EMAIL", "fixture@example.test")
	t.Setenv("GIT_COMMITTER_NAME", "Room fixture")
	t.Setenv("GIT_COMMITTER_EMAIL", "fixture@example.test")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_AGENTS_DIR", t.TempDir())
	t.Setenv("BASHY_FLEET_SEEDS", "roster")
	t.Setenv("BASHY_AGENT", "")
	t.Setenv("BASHY_PRINCIPAL", "")
	oldDetect := bus.DetectHarness
	bus.DetectHarness = nil
	t.Cleanup(func() { bus.DetectHarness = oldDetect })

	store := filepath.Join(t.TempDir(), "room.git")
	storageGit(t, "init", "--bare", "--initial-branch=discussion", store)
	return store
}

func storageHostFixture(t *testing.T, home, host, user string) {
	t.Helper()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_MEET_DIR", filepath.Join(home, "meet"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("USER", user)
	t.Setenv("LOGNAME", user)
	t.Setenv("USERNAME", user)
	cfg := filepath.Join(home, "config", "outpost")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "agent.json"), []byte(fmt.Sprintf(`{"cloudbox":{"host":%q}}`, host)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeStorageRoom(t *testing.T, remote, author, other string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("BASHY_MEET_DIR"), storageRoomID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	st := meet.State{
		ID: storageRoomID, Room: 1, Shared: true, Board: true, Storage: remote,
		Topic: "Storage fixture", Human: author, Observers: []string{other},
		Status: "open", Created: time.Now(), Cwd: t.TempDir(), Out: meet.OutStore,
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSharedStorageInboxDelivery(t *testing.T) {
	fetchStoresEveryPass(t) // writes the store and reads it back at once
	store := storageFixture(t)
	a, b := t.TempDir(), t.TempDir()
	storageHostFixture(t, a, "host-a", "alice")
	writeStorageRoom(t, store, "alice", "bob@host-b")

	prevRelay := meet.RelayShared
	meet.RelayShared = func(*meet.State, meet.Event) error {
		t.Error("a storage-backed post called the session relay")
		return errors.New("unexpected session relay")
	}
	t.Cleanup(func() { meet.RelayShared = prevRelay })
	ev, err := meet.PostAs(storageRoomID, "alice", "all", "the first room post")
	if err != nil {
		t.Fatal(err)
	}
	msgPath := "rooms/" + storageRoomID + "/msg/" + strings.TrimPrefix(ev.Origin.Source, "session:") + ".json"
	if got := storageGit(t, "-C", store, "ls-tree", "-r", "--name-only", "HEAD"); got != msgPath {
		t.Fatalf("stored files = %q, want %q", got, msgPath)
	}
	var envelope meet.SharedEvent
	if err := json.Unmarshal([]byte(storageGit(t, "-C", store, "show", "HEAD:"+msgPath)), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.From != "alice@host-a" || envelope.To != meet.AllSeats || envelope.Kind != "message" ||
		envelope.Body != ev.Text || !envelope.At.Equal(ev.TS) || envelope.Topic != "Storage fixture" ||
		!slices.Contains(envelope.Roster, "bob@host-b") {
		t.Fatalf("stored envelope = %+v", envelope)
	}

	storageHostFixture(t, b, "host-b", "bob")
	prevStores := meet.SharedStorageAddresses
	meet.SharedStorageAddresses = func() []string { return []string{store} }
	t.Cleanup(func() { meet.SharedStorageAddresses = prevStores })
	checkout := sessionTestEnv(t, "", &fakeSessionClient{})
	t.Setenv("BASHY_HOME", b) // sessionTestEnv clears it for the session-only fixtures
	pull := func() (DeliveryReport, error) {
		return DeliverRemoteMail(context.Background(), checkout, "bob")
	}
	if rep, err := pull(); err != nil || rep.Delivered != 1 || rep.Skipped == "" {
		t.Fatalf("first storage pass without a session: %+v, %v", rep, err)
	}
	mirror, _, err := meet.Room(storageRoomID)
	if err != nil || mirror.Storage != store || mirror.Topic != "Storage fixture" {
		t.Fatalf("mirror: %+v, %v", mirror, err)
	}
	rooms, err := meet.Rooms()
	if err != nil || len(rooms) != 1 || !slices.Contains(rooms[0].Members, "bob") {
		t.Fatalf("inbox rooms: %+v, %v", rooms, err)
	}
	assertInbox := func() {
		t.Helper()
		directed, other, _, through, err := meet.UnreadRecords(storageRoomID, "bob", 0)
		if err != nil || len(directed) != 1 || len(other) != 0 || through != 1 ||
			directed[0].Event.Text != ev.Text || directed[0].Event.Origin.Source != ev.Origin.Source {
			t.Fatalf("inbox records: %v / %v through %d (%v)", directed, other, through, err)
		}
	}
	assertInbox()
	meet.SharedStorageAddresses = nil // the mirror now supplies the store address
	if rep, err := pull(); err != nil || rep.Delivered != 0 {
		t.Fatalf("second storage pass: %+v, %v", rep, err)
	}
	assertInbox()
	cursors, err := filepath.Glob(filepath.Join(b, "feed", "sinks", "*", "seen.json"))
	if err != nil || len(cursors) != 1 {
		t.Fatalf("store cursors: %v, %v", cursors, err)
	}
	before, err := os.ReadFile(cursors[0])
	if err != nil || !bytes.Contains(before, []byte(msgPath)) {
		t.Fatalf("cursor = %s, %v", before, err)
	}

	// An existing mirror keeps its own roster, even when a file claims to
	// seat a new sender. A new room still requires a sender on its roster.
	for _, room := range []string{storageRoomID, "unopened-room"} {
		refused := meet.SharedEvent{ID: bus.NewPostID(), RoomID: room,
			From: "outsider@host-a", Body: "refuse this", Roster: []string{"alice@host-a"},
		}
		if room == storageRoomID {
			refused.Roster = append(refused.Roster, refused.From)
		}
		data, err := json.Marshal(refused)
		if err != nil {
			t.Fatal(err)
		}
		path := "rooms/" + room + "/msg/" + refused.ID + ".json"
		if err := feed.PutGitStoreFile(context.Background(), store, path, data); err != nil {
			t.Fatal(err)
		}
	}
	if rep, err := pull(); err == nil || strings.Count(err.Error(), "meet-storage-sender-not-seated") != 2 || rep.Delivered != 0 {
		t.Fatalf("invalid sender pass: %+v, %v", rep, err)
	}
	if _, _, err := meet.Room("unopened-room"); err == nil {
		t.Fatal("refused sender created a mirror")
	}
	assertInbox()
	after, err := os.ReadFile(cursors[0])
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("refused files advanced the cursor: %s, %v", after, err)
	}
}

func TestSharedStorageIntakeWithUnavailableProfile(t *testing.T) {
	ownerStore, incomingStore, teamStore := storageFixture(t), storageFixture(t), storageFixture(t)
	profile := social.Profile{ID: "p-owner", Visibility: social.VisibilityPrivate, Cards: map[string]social.Card{
		"owner": {Links: []string{ownerStore + "#bashy-circle-storage=owner"}},
		"team":  {Links: []string{teamStore + "#bashy-circle-storage=team"}},
	}}
	var profileErr error
	configureCircleIntake(t, incomingStore, profile, &profileErr)
	ownerRoom, err := meet.Create(meet.CreateOptions{Topic: "Owner board", Circle: "owner", Board: true,
		Human: "bob", Participants: []string{"alice@host-a"}})
	if err != nil {
		t.Fatal(err)
	}
	putCircleIntakePost(t, ownerStore, ownerRoom.ID, "owner post")
	putCircleIntakePost(t, incomingStore, storageRoomID, "contact's circle post")
	putCircleIntakePost(t, teamStore, "team-room-fixture", "member circle post")

	profileErr = errors.New("fixture profile read failed")
	if got := contacts.CircleStorageAddresses(); !slices.Equal(got, []string{incomingStore}) {
		t.Fatalf("circle stores during profile outage = %v", got)
	}
	// The hold never fails the pass: the contact post delivers while the
	// result names the held owner store with the read error and its fix.
	if intake, err := meet.DeliverSharedStorage(t.Context()); intake.Delivered != 1 || err != nil {
		t.Fatalf("intake during profile outage = %+v, %v", intake, err)
	} else if len(intake.Held) != 1 || !strings.Contains(intake.Held[0], ownerStore) ||
		!strings.Contains(intake.Held[0], "could not read the paired profile") {
		t.Fatalf("held owner store during profile outage = %q", intake.Held)
	}
	assertCircleIntakePost(t, storageRoomID, "contact's circle post")
	directed, other, _, _, err := meet.UnreadRecords(ownerRoom.ID, "bob", 0)
	if err != nil || len(directed)+len(other) != 0 {
		t.Fatalf("owner post was filed during profile outage: %v / %v (%v)", directed, other, err)
	}
	if _, _, err := meet.Room("team-room-fixture"); err == nil {
		t.Fatal("member store was polled during profile outage")
	}
	profileErr = nil
	if intake, err := meet.DeliverSharedStorage(t.Context()); intake.Delivered != 1 || err != nil || len(intake.Held) != 0 {
		t.Fatalf("retry after profile recovery = %+v, %v", intake, err)
	}
	assertCircleIntakePost(t, ownerRoom.ID, "owner post")
	if _, _, err := meet.Room("team-room-fixture"); err == nil {
		t.Fatal("private profile polled its own member store after recovery")
	}
}

// While the own profile cannot be read, an owner store stays fail-closed —
// neither polled nor written — and the pass still succeeds: other stores
// deliver while the report names the held owner store with the read error
// and its fix.
func TestSharedStorageOutageHoldReachesDeliveryReport(t *testing.T) {
	ownerStore, incomingStore, teamStore := storageFixture(t), storageFixture(t), storageFixture(t)
	profile := social.Profile{ID: "p-owner", Visibility: social.VisibilityMembers, Cards: map[string]social.Card{
		"owner": {Links: []string{ownerStore + "#bashy-circle-storage=owner"}},
		"team":  {Links: []string{teamStore + "#bashy-circle-storage=team"}},
	}}
	var profileErr error
	configureCircleIntake(t, incomingStore, profile, &profileErr)
	ownerRoom, err := meet.Create(meet.CreateOptions{Topic: "Owner board", Circle: "owner", Board: true,
		Human: "bob", Participants: []string{"alice@host-a"}})
	if err != nil {
		t.Fatal(err)
	}
	putCircleIntakePost(t, ownerStore, ownerRoom.ID, "owner post")
	putCircleIntakePost(t, incomingStore, storageRoomID, "contact's circle post")
	putCircleIntakePost(t, teamStore, "team-room-fixture", "member circle post")

	profileErr = errors.New("fixture profile read failed")
	home := os.Getenv("BASHY_HOME")
	checkout := sessionTestEnv(t, "", &fakeSessionClient{})
	t.Setenv("BASHY_HOME", home) // sessionTestEnv clears it for the session-only fixtures
	rep, err := DeliverRemoteMail(context.Background(), checkout, "bob")
	if err != nil || rep.Delivered != 1 {
		t.Fatalf("storage pass during profile outage: %+v, %v", rep, err)
	}
	if len(rep.Held) != 1 || !strings.Contains(rep.Held[0], ownerStore) ||
		!strings.Contains(rep.Held[0], "could not read the paired profile") ||
		!strings.Contains(rep.Held[0], "bashy profile show") {
		t.Fatalf("held owner store during profile outage: %q", rep.Held)
	}
	assertCircleIntakePost(t, storageRoomID, "contact's circle post")
	directed, other, _, _, err := meet.UnreadRecords(ownerRoom.ID, "bob", 0)
	if err != nil || len(directed)+len(other) != 0 {
		t.Fatalf("owner post was filed during profile outage: %v / %v (%v)", directed, other, err)
	}
	if _, _, err := meet.Room("team-room-fixture"); err == nil {
		t.Fatal("member store was polled during profile outage")
	}
}

func TestPrivateProfileContactChatInAnotherOwnersCircle(t *testing.T) {
	incomingStore := storageFixture(t)
	profile := social.Profile{ID: "p-owner", Visibility: social.VisibilityPrivate}
	configureCircleIntake(t, incomingStore, profile, nil)
	peer := book.Recipient{ID: "p-contact"}

	// The peer's post arrives before any local mirror exists. The room id is
	// the stable pair hash the membership check recomputes on intake.
	sum := sha256.Sum256([]byte("p-contact/team\x00p-contact\x00p-owner"))
	roomID := "chat-" + hex.EncodeToString(sum[:])
	peerPost := meet.SharedEvent{ID: bus.NewPostID(), RoomID: roomID, ChatCircle: "p-contact/team",
		Roster: []string{"p-owner", "p-contact"}, From: "p-contact", Body: "hello from the peer"}
	data, err := json.Marshal(peerPost)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutGitStoreFile(t.Context(), incomingStore, "rooms/"+roomID+"/msg/"+peerPost.ID+".json", data); err != nil {
		t.Fatal(err)
	}
	if intake, err := meet.DeliverSharedStorage(t.Context()); intake.Delivered != 1 || err != nil {
		t.Fatalf("contact chat intake on a private profile = %d, %v", intake.Delivered, err)
	}
	rooms, err := meet.ContactChats(peer.ID, true)
	if err != nil || len(rooms) != 1 || rooms[0].ID != roomID || rooms[0].Circle != "p-contact/team" {
		t.Fatalf("contact chat mirror = %+v, %v", rooms, err)
	}
	if len(rooms[0].Events) != 1 || rooms[0].Events[0].Text != "hello from the peer" {
		t.Fatalf("contact chat transcript = %+v", rooms[0].Events)
	}

	// The private profile can still reply in the peer's circle: resolving,
	// recording and publishing the post consults no visibility gate.
	if got, err := meet.SendContactChat(t.Context(), peer, "hello from a private profile"); err != nil || got != roomID {
		t.Fatalf("contact chat send on a private profile = %q, %v", got, err)
	}
	rooms, err = meet.ContactChats(peer.ID, true)
	if err != nil || len(rooms) != 1 || len(rooms[0].Events) != 2 ||
		rooms[0].Events[1].Text != "hello from a private profile" {
		t.Fatalf("contact chat transcript after reply = %+v, %v", rooms, err)
	}
}

func TestPrivateProfileVisitorQuestionInAnotherOwnersCircle(t *testing.T) {
	incomingStore := storageFixture(t)
	profile := social.Profile{ID: "p-owner", Visibility: social.VisibilityPrivate}
	configureCircleIntake(t, incomingStore, profile, nil)
	peer := book.Recipient{ID: "p-contact"}

	// A private profile can still ask in another owner's circle: the send
	// path resolves the peer's store without consulting visibility.
	if _, err := meet.SendVisitorQuestion(t.Context(), "fixture-app", peer, "question from a private profile"); err != nil {
		t.Fatalf("visitor send on a private profile: %v", err)
	}

	// The serving peer answers from its own host, addressed to this profile
	// on the peer's circle store. Intake files it into the dedicated room.
	sum := sha256.Sum256([]byte("fixture-app\x00p-contact/team\x00p-contact\x00p-owner"))
	peerRoom := "visitor-questions-" + hex.EncodeToString(sum[:])
	answer := meet.SharedEvent{ID: bus.NewPostID(), RoomID: peerRoom, ChatCircle: "p-contact/team",
		VisitorApp: "fixture-app", Roster: []string{"p-contact", "p-owner"},
		From: "p-contact", To: "p-owner", Body: "answer from the circle host"}
	data, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutGitStoreFile(t.Context(), incomingStore, "rooms/"+peerRoom+"/msg/"+answer.ID+".json", data); err != nil {
		t.Fatal(err)
	}
	if intake, err := meet.DeliverSharedStorage(t.Context()); intake.Delivered != 1 || err != nil {
		t.Fatalf("visitor intake on a private profile = %d, %v", intake.Delivered, err)
	}
	// The answer is addressed to the profile, so it is read back as the
	// profile: a local seat is not its addressee.
	directed, other, _, err := meet.HistoryRecords(peerRoom, "p-owner", 0)
	if err != nil || len(directed)+len(other) != 1 {
		t.Fatalf("visitor inbox = %v / %v (%v)", directed, other, err)
	}
	for _, rec := range append(directed, other...) {
		if rec.Event.Text != "answer from the circle host" {
			t.Fatalf("visitor inbox = %v / %v", directed, other)
		}
	}
}

func TestSharedStorageIntakeOutageWithoutMirror(t *testing.T) {
	t.Chdir(t.TempDir())
	store := storageFixture(t)
	profile := social.Profile{ID: "p-owner", Visibility: social.VisibilityMembers}
	var profileErr error
	configureCircleIntake(t, store, profile, &profileErr)
	putCircleIntakePost(t, store, storageRoomID, "contact's circle post")

	profileErr = errors.New("fixture profile read failed")
	if intake, err := meet.DeliverSharedStorage(t.Context()); intake.Delivered != 1 || err != nil ||
		len(intake.Held) != 1 || !strings.Contains(intake.Held[0], "fixture profile read failed") {
		t.Fatalf("intake during profile outage without a mirror = %+v, %v", intake, err)
	}
	cmd := NewOutpostChatCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"read"})
	if err := cmd.Execute(); err != nil || !strings.Contains(out.String(), "fixture profile read failed") ||
		!strings.Contains(out.String(), "bashy profile show --json") {
		t.Fatalf("chat read during profile outage = %q, %v", out.String(), err)
	}
	assertCircleIntakePost(t, storageRoomID, "contact's circle post")
}

func TestSharedStorageIntakeHoldsContactChatDuringOutage(t *testing.T) {
	store := storageFixture(t)
	profile := social.Profile{ID: "p-owner", Visibility: social.VisibilityMembers}
	var profileErr error
	configureCircleIntake(t, store, profile, &profileErr)
	// A contact-chat post cannot be authorized while the profile is
	// unreadable, so it stays pending while ordinary posts still deliver.
	sum := sha256.Sum256([]byte("p-contact/team\x00p-contact\x00p-owner"))
	chatRoom := "chat-" + hex.EncodeToString(sum[:])
	chatPost := meet.SharedEvent{ID: bus.NewPostID(), RoomID: chatRoom, ChatCircle: "p-contact/team",
		Roster: []string{"p-owner", "p-contact"}, From: "p-contact", Body: "held contact post"}
	data, err := json.Marshal(chatPost)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutGitStoreFile(t.Context(), store, "rooms/"+chatRoom+"/msg/"+chatPost.ID+".json", data); err != nil {
		t.Fatal(err)
	}

	profileErr = errors.New("fixture profile read failed")
	if intake, err := meet.DeliverSharedStorage(t.Context()); intake.Delivered != 0 || err == nil ||
		!strings.Contains(err.Error(), "could not read the paired profile") {
		t.Fatalf("intake during profile outage = %d, %v", intake.Delivered, err)
	}
	if _, _, err := meet.Room(chatRoom); err == nil {
		t.Fatal("contact post was filed during profile outage")
	}
	// Once the profile reads again the pending post authorizes and files.
	profileErr = nil
	if intake, err := meet.DeliverSharedStorage(t.Context()); intake.Delivered != 1 || err != nil {
		t.Fatalf("retry after profile recovery = %d, %v", intake.Delivered, err)
	}
	rooms, err := meet.ContactChats("p-contact", true)
	if err != nil || len(rooms) != 1 || rooms[0].ID != chatRoom ||
		len(rooms[0].Events) != 1 || rooms[0].Events[0].Text != "held contact post" {
		t.Fatalf("contact chat mirror after recovery = %+v, %v", rooms, err)
	}
}

func TestPrivateProfileReceivesIncomingCircleStorage(t *testing.T) {
	store := storageFixture(t)
	configureCircleIntake(t, store, social.Profile{ID: "p-owner", Visibility: social.VisibilityPrivate}, nil)
	putCircleIntakePost(t, store, storageRoomID, "contact's circle post")
	if intake, err := meet.DeliverSharedStorage(t.Context()); intake.Delivered != 1 || err != nil {
		t.Fatalf("incoming circle intake on a private profile = %d, %v", intake.Delivered, err)
	}
	assertCircleIntakePost(t, storageRoomID, "contact's circle post")
	if address, err := contacts.CircleStorage(t.Context(), "p-contact/team"); address != store || err != nil {
		t.Fatalf("incoming circle resolution on a private profile = %q, %v", address, err)
	}
}

func configureCircleIntake(t *testing.T, incomingStore string, profile social.Profile, profileErr *error) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(social.StorageTestOverride, "1")
	storageHostFixture(t, home, "host-b", "bob")
	const portal = "https://circle-intake.test"
	const pairing = `{"cloudbox":{"host":"host-b","portal_url":"` + portal + `","token":"fixture-owner"}}`
	if err := os.WriteFile(filepath.Join(home, "config", "outpost", "agent.json"), []byte(pairing), 0o600); err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = transport })
	http.DefaultTransport = chatFixtureTransport(func(req *http.Request) (*http.Response, error) {
		if isBufferPath(req.URL.Path) {
			return bufferNotOffered(), nil
		}
		var data []byte
		switch req.URL.String() {
		case portal + "/api/v1/profile":
			if profileErr != nil && *profileErr != nil {
				return nil, *profileErr
			}
			var err error
			data, err = json.Marshal(profile)
			if err != nil {
				return nil, err
			}
		case portal + "/api/v1/peers":
			data = []byte(`{"peers":[{"host":"host-a","owned":true}]}`)
		default:
			return nil, fmt.Errorf("unexpected hub request: %s", req.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data)), Header: make(http.Header)}, nil
	})
	cache, err := book.Open("", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Update(func(b *book.Book) error {
		const contact = "p-contact"
		b.Members = map[string]string{contact: "contact@example.invalid"}
		b.CircleOwners = map[string]bool{contact: true}
		b.Cards[contact] = social.View{ID: contact, Card: social.Card{
			Links: []string{incomingStore + "#bashy-circle-storage=team"},
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func putCircleIntakePost(t *testing.T, store, room, body string) {
	t.Helper()
	ev := meet.SharedEvent{ID: bus.NewPostID(), RoomID: room, From: "alice@host-a",
		To: meet.AllSeats, Roster: []string{"alice@host-a", "bob@host-b"}, Body: body}
	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := feed.PutGitStoreFile(t.Context(), store, "rooms/"+room+"/msg/"+ev.ID+".json", data); err != nil {
		t.Fatal(err)
	}
}

func assertCircleIntakePost(t *testing.T, room, body string) {
	t.Helper()
	directed, other, _, _, err := meet.UnreadRecords(room, "bob", 0)
	if err != nil || len(directed) != 1 || len(other) != 0 || directed[0].Event.Text != body {
		t.Fatalf("inbox for %s = %v / %v (%v)", room, directed, other, err)
	}
}

func TestSharedStorageSendFailureKeepsLocalPost(t *testing.T) {
	store := storageFixture(t)
	// A rejecting receive hook emulates a store that can be cloned and read
	// but whose server refuses writes.
	hook := filepath.Join(store, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nprintf 'read-only store\\n' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, address, code string }{
		{"unreachable", filepath.Join(t.TempDir(), "missing.git"), "git-store-write"},
		{"read-only", store, "git-store-push"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storageHostFixture(t, t.TempDir(), "host-a", "alice")
			writeStorageRoom(t, tc.address, "alice", "bob@host-b")
			cmd := meet.NewMeetCmd()
			cmd.SetArgs([]string{"tell", storageRoomID, "--as", "alice", "preserve this local post"})
			cmd.SetOut(&bytes.Buffer{})
			cmd.SetErr(&bytes.Buffer{})
			if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), tc.code) || !strings.Contains(err.Error(), "saved locally") {
				t.Fatalf("tell error = %v", err)
			}
			data, err := os.ReadFile(filepath.Join(os.Getenv("BASHY_MEET_DIR"), storageRoomID, "transcript.jsonl"))
			if err != nil || bytes.Count(data, []byte("preserve this local post")) != 1 {
				t.Fatalf("local transcript = %s, %v", data, err)
			}
		})
	}
}

func TestSharedStorageConcurrentFirstPosts(t *testing.T) {
	store := storageFixture(t)
	barrier := t.TempDir()
	hooks := filepath.Join(barrier, "hooks")
	if err := os.Mkdir(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	// Both pushes advertise the same starting branch before either offers
	// its update. The retry writes a separate marker, then passes freely.
	prePush := `#!/bin/sh
set -eu
marker="$BASHY_TEST_STORE_BARRIER/$USER"
if test -f "$marker"; then
    : > "$marker.retry"
    exit 0
fi
: > "$marker"
i=0
until test -f "$BASHY_TEST_STORE_BARRIER/$BASHY_TEST_STORE_PEER"; do
    i=$((i + 1))
    test "$i" -lt 15 || exit 1
    sleep 1
done
`
	if err := os.WriteFile(filepath.Join(hooks, "pre-push"), []byte(prePush), 0o755); err != nil {
		t.Fatal(err)
	}
	storageGit(t, "config", "--global", "core.hooksPath", hooks)
	t.Setenv("BASHY_TEST_STORE_BARRIER", barrier)

	a, b := t.TempDir(), t.TempDir()
	storageHostFixture(t, a, "host-a", "alice")
	writeStorageRoom(t, store, "alice", "bob@host-b")
	storageHostFixture(t, b, "host-b", "bob")
	writeStorageRoom(t, store, "bob", "alice@host-a")

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	start := func(home, user, peer string) (*exec.Cmd, *bytes.Buffer) {
		t.Helper()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSharedStoragePostProcess$")
		cmd.Env = append(os.Environ(), "BASHY_TEST_STORE_HOME="+home, "BASHY_TEST_STORE_AUTHOR="+user,
			"BASHY_TEST_STORE_PEER="+peer)
		out := new(bytes.Buffer)
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd, out
	}
	postA, outA := start(a, "alice", "bob")
	postB, outB := start(b, "bob", "alice")
	for _, writer := range []struct {
		cmd *exec.Cmd
		out *bytes.Buffer
	}{{postA, outA}, {postB, outB}} {
		if err := writer.cmd.Wait(); err != nil {
			t.Errorf("concurrent post: %v\n%s", err, writer.out)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	if retries, err := filepath.Glob(filepath.Join(barrier, "*.retry")); err != nil || len(retries) != 1 {
		t.Fatalf("expected one rejected push and retry, got %v (%v)", retries, err)
	}
	paths := strings.Fields(storageGit(t, "-C", store, "ls-tree", "-r", "--name-only", "HEAD"))
	if len(paths) != 2 {
		t.Fatalf("the store should contain both posts: %v", paths)
	}
	for _, host := range []struct{ home, name, author, peer string }{
		{a, "host-a", "alice", "bob"}, {b, "host-b", "bob", "alice"},
	} {
		storageHostFixture(t, host.home, host.name, host.author)
		if intake, err := meet.DeliverSharedStorage(ctx); err != nil || intake.Delivered != 1 {
			t.Fatalf("%s delivery: %d, %v", host.name, intake.Delivered, err)
		}
		directed, other, _, through, err := meet.UnreadRecords(storageRoomID, host.author, 0)
		if err != nil || len(other) != 1 || len(directed) != 0 || through != 2 || other[0].Event.Text != "post from "+host.peer {
			t.Fatalf("%s inbox: %v / %v through %d (%v)", host.name, directed, other, through, err)
		}
	}
}

func TestSharedStoragePostProcess(t *testing.T) {
	home := os.Getenv("BASHY_TEST_STORE_HOME")
	if home == "" {
		return
	}
	bus.DetectHarness = nil
	author := os.Getenv("BASHY_TEST_STORE_AUTHOR")
	host := "host-a"
	if author == "bob" {
		host = "host-b"
	}
	storageHostFixture(t, home, host, author)
	if _, err := meet.PostAs(storageRoomID, author, "", "post from "+author); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerMeetPostRechecksProfile(t *testing.T) {
	store, replacement := storageFixture(t), storageFixture(t)
	cards := map[string]social.Card{"owner": {Links: []string{store + "#bashy-circle-storage=owner"}}}
	profile := social.Profile{ID: "p-owner", Visibility: social.VisibilityPrivate, Cards: cards}
	var profileErr error
	configureCircleIntake(t, store, profile, &profileErr)
	room, err := meet.Create(meet.CreateOptions{Topic: "Owner board", Circle: "owner", Board: true, Human: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := meet.PostAs(room.ID, "bob", "all", "before rotation"); err != nil {
		t.Fatal(err)
	}
	chatID, err := meet.SendOutpostChat(t.Context(), "bob", bus.RemoteRoute{Owned: true, Participant: "alice@host-a"}, "outpost chat before rotation")
	if err != nil {
		t.Fatal(err)
	}
	head := storageGit(t, "-C", store, "rev-parse", "HEAD")
	for _, tc := range []struct {
		name, address, repair string
		profileFailure        error
	}{
		{name: "rotation", address: replacement, repair: "bashy profile storage verify owner"},
		{name: "removal", repair: "bashy fix-hub-storage"},
		{name: "outage", repair: "fixture profile read failed", profileFailure: errors.New("fixture profile read failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.address != "" {
				cards["owner"] = social.Card{Links: []string{tc.address + "#bashy-circle-storage=owner"}}
			} else {
				delete(cards, "owner")
			}
			profileErr = tc.profileFailure
			for _, id := range []string{room.ID, chatID} {
				if _, err := meet.PostAs(id, "bob", "all", "after "+tc.name); err == nil || !strings.Contains(err.Error(), tc.repair) {
					t.Errorf("post in %s = %v", id, err)
				}
			}
		})
	}
	if got := storageGit(t, "-C", store, "rev-parse", "HEAD"); got != head {
		t.Errorf("old store advanced from %s to %s", head, got)
	}
}

func TestIntakeOutpostChatReportsProfileReadFailure(t *testing.T) {
	store := storageFixture(t)
	var profileErr error
	configureCircleIntake(t, store, social.Profile{ID: "p-owner"}, &profileErr)
	// A configured store can contain an outpost chat whose ownership cannot
	// be established while the profile is unavailable.
	putCircleIntakePost(t, store, "outpost-chat-fixture", "pending ownership check")
	profileErr = errors.New("fixture profile read failed")
	intake, err := meet.DeliverSharedStorage(t.Context())
	if intake.Delivered != 0 || err == nil || !strings.Contains(err.Error(), profileErr.Error()) ||
		strings.Contains(err.Error(), "sender-not-seated") {
		t.Fatalf("outpost chat intake = %+v, %v", intake, err)
	}
}

func TestIntakeDoesNotPollContactsOwnerStorageLink(t *testing.T) {
	store := storageFixture(t)
	configureCircleIntake(t, store, social.Profile{ID: "p-owner"}, nil)
	cache, err := book.Open("", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Update(func(b *book.Book) error {
		b.Cards["p-contact"] = social.View{ID: "p-contact", Card: social.Card{
			Links: []string{store + "#bashy-circle-storage=owner"},
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	putCircleIntakePost(t, store, storageRoomID, "reserved card fixture")
	if addresses := contacts.CircleStorageAddresses(); len(addresses) != 0 {
		t.Errorf("intake addresses = %v", addresses)
	}
	if intake, err := meet.DeliverSharedStorage(t.Context()); err != nil || intake.Delivered != 0 {
		t.Fatalf("contact owner-store intake = %+v, %v", intake, err)
	}
}

func TestHalfPairedHostCannotUseOwnerStoreFromEnvironmentAccount(t *testing.T) {
	store := storageFixture(t)
	profile := social.Profile{ID: "p-owner", Cards: map[string]social.Card{
		"owner": {Links: []string{store + "#bashy-circle-storage=owner"}},
	}}
	configureCircleIntake(t, store, profile, nil)
	pairing := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "outpost", "agent.json")
	if err := os.WriteFile(pairing, []byte(`{"cloudbox":{"host":"host-b"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_CLOUDBOX_URL", "https://circle-intake.test")
	t.Setenv("BASHY_FLEET_TOKEN", "fixture-fallback")
	if _, err := contacts.CircleStorage(t.Context(), "owner"); err == nil || !strings.Contains(err.Error(), "outpost peers status") {
		t.Errorf("owner store on half-paired host = %v", err)
	}
}

func TestChatReadReportsPendingStorePost(t *testing.T) {
	fetchStoresEveryPass(t) // writes the store and reads it back at once
	t.Chdir(t.TempDir())
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	store := storageFixture(t)
	profile := social.Profile{ID: "p-owner", Visibility: social.VisibilityPrivate, Cards: map[string]social.Card{
		social.OutpostStorageCircle: {Links: []string{store + "#bashy-circle-storage=owner"}},
	}}
	configureCircleIntake(t, store, profile, nil)

	const heldRoom = "unknown-room-fixture"
	const heldBody = "held fixture message"
	const readableBody = "readable fixture message"
	put := func(room, id, envelope string) {
		t.Helper()
		if err := feed.PutGitStoreFile(t.Context(), store, "rooms/"+room+"/msg/"+id+".json", []byte(envelope)); err != nil {
			t.Fatal(err)
		}
	}
	put(heldRoom, "held-post", fmt.Sprintf(`{"id":"held-post","room_id":%q,"from":"alice@host-a","body":%q}`, heldRoom, heldBody))

	roster := []string{"alice@host-a", "bob@host-b"}
	room := fmt.Sprintf("outpost-chat-%x", sha256.Sum256([]byte(strings.Join(roster, "\x00"))))
	event, err := json.Marshal(meet.SharedEvent{ID: "readable-post", RoomID: room, From: roster[0], Roster: roster, Body: readableBody})
	if err != nil {
		t.Fatal(err)
	}
	put(room, "readable-post", string(event))

	read := func() (string, string, error) {
		cmd := NewOutpostChatCmd()
		var stdout, stderr bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		cmd.SetArgs([]string{"read"})
		err := cmd.Execute()
		return stdout.String(), stderr.String(), err
	}
	for range 2 {
		out, diagnostics, err := read()
		if err != nil || strings.Count(out, readableBody) != 1 || strings.Contains(out, heldBody) ||
			strings.Count(diagnostics, "[minimal-envelope-held]") != 1 ||
			!strings.Contains(diagnostics, "the room is not known here") ||
			!strings.Contains(diagnostics, "bashy meet show "+heldRoom) {
			t.Fatalf("chat read = stdout %q, stderr %q, error %v", out, diagnostics, err)
		}
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("BASHY_MEET_DIR"), heldRoom)); !os.IsNotExist(err) {
		t.Fatalf("held room should have no local mirror, stat returned %v", err)
	}

	// Inbox's delivery adapter still supplies the warning its renderer consumes.
	report, err := DeliverRemoteMail(t.Context(), t.TempDir(), "bob")
	if len(report.Held) != 1 || err == nil || strings.Count(err.Error(), "[minimal-envelope-held]") != 1 {
		t.Fatalf("inbox delivery = %+v, %v", report, err)
	}

	put(room, "invalid-post", "{")
	_, diagnostics, err := read()
	if err == nil || !strings.Contains(err.Error(), "invalid post") ||
		!strings.Contains(err.Error(), "bashy profile storage verify owner --file") ||
		strings.Contains(err.Error(), "[minimal-envelope-held]") ||
		strings.Count(diagnostics, "[minimal-envelope-held]") != 1 {
		t.Fatalf("chat read with invalid storage = stderr %q, error %v", diagnostics, err)
	}

	if err := os.Rename(store, store+".offline"); err != nil {
		t.Fatal(err)
	}
	// The saved copy is read; the store that is not in sync is one line.
	_, diagnostics, err = read()
	if strings.Count(diagnostics, meet.StoreNotSynced) != 1 || !strings.Contains(diagnostics, "git-store-pull") ||
		!strings.Contains(diagnostics, "bashy profile storage verify --address") {
		t.Fatalf("chat read with unreachable storage = stderr %q, error %v", diagnostics, err)
	}
	if strings.Contains(diagnostics, "bashy-store-notice-v1 ") {
		t.Fatalf("a text read wrote the structured line: %q", diagnostics)
	}

	// With --json (bashy adds the flag to this command) the same read also
	// writes one structured line, with the last fetch that worked.
	cmd := NewOutpostChatCmd()
	for _, sub := range cmd.Commands() {
		if sub.Name() == "read" {
			sub.Flags().Bool("json", false, "")
		}
	}
	var stderr bytes.Buffer
	cmd.SetOut(io.Discard)
	cmd.SetErr(&stderr)
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetArgs([]string{"read", "--json"})
	_ = cmd.Execute()
	notice := storeNoticeLine(t, stderr.String())
	if last, err := time.Parse(time.RFC3339, notice.LastGood); notice.Store != store || err != nil || time.Since(last) > time.Hour {
		t.Fatalf("notice = %+v", notice)
	}
}

// storeNoticeLine is the one structured line of stderr, as the Brief reads it.
func storeNoticeLine(t *testing.T, stderr string) (n struct {
	Store    string `json:"store"`
	LastGood string `json:"last_good"`
	More     int    `json:"more"`
}) {
	t.Helper()
	var lines []string
	for _, line := range strings.Split(stderr, "\n") {
		if rest, ok := strings.CutPrefix(line, "bashy-store-notice-v1 "); ok {
			lines = append(lines, rest)
		}
	}
	if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &n) != nil {
		t.Fatalf("want one notice line, stderr = %q", stderr)
	}
	if path := os.Getenv("BASHY_TEST_PRODUCER_OUT"); path != "" {
		if err := os.WriteFile(path, []byte(stderr), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return n
}

// fetchStoresEveryPass turns off the intake's store fetch window for a test
// that writes a store and reads it back within the same second.
func fetchStoresEveryPass(t *testing.T) {
	t.Helper()
	prev := meet.StoreFetchWindow
	meet.StoreFetchWindow = 0
	t.Cleanup(func() { meet.StoreFetchWindow = prev })
}
