package meet

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/social"
)

func TestGroupAdmissionAcrossThreeAccounts(t *testing.T) {
	fetchStoresEveryPass(t) // each step writes the store, then reads it at once
	fleettest.Ring(t)
	t.Setenv(social.StorageTestOverride, "1")
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_AGENT", "")
	t.Setenv("BASHY_API_KEY", "")
	t.Setenv("BASHY_CLOUDBOX_URL", "")
	t.Setenv("BASHY_FLEET_TOKEN", "")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))

	hub := cloudboxfake.New(t)
	hub.EnableChatBuffer()
	store := filepath.Join(t.TempDir(), "circle.git")
	if _, err := gogit.PlainInit(store, true); err != nil {
		t.Fatal(err)
	}
	const circle, group, otherGroup = "team", "devs", "reviewers"
	type account struct{ id, name, email, token, home string }
	newAccount := func(name string, cards map[string]social.Card) account {
		t.Helper()
		a := account{id: "profile-" + name, name: name, email: name + "@example.invalid", home: t.TempDir()}
		a.token = hub.AddOwner(a.email)
		hub.SeedProfile(a.email, social.Profile{ID: a.id, Visibility: social.VisibilityMembers, Cards: cards})
		pairing := hub.PairHost(t, a.token, a.name)
		record, err := json.Marshal(map[string]any{"cloudbox": map[string]string{
			"host": a.name, "token": pairing, "portal_url": hub.URL(), "owner_email": a.email,
		}})
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(a.home, "outpost")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "agent.json"), record, 0o600); err != nil {
			t.Fatal(err)
		}
		return a
	}
	ownerCards := map[string]social.Card{circle: {Links: []string{store + "#bashy-circle-storage=" + circle}}}
	a := newAccount("organizer", ownerCards)
	b := newAccount("reader", nil)
	c := newAccount("latecomer", nil)
	useAccount := func(a account) {
		t.Helper()
		for _, key := range []string{"HOME", "USERPROFILE", "BASHY_HOME", "XDG_CONFIG_HOME", "BASHY_CAPABILITY_DIR"} {
			t.Setenv(key, a.home)
		}
		t.Setenv("BASHY_MEET_DIR", filepath.Join(a.home, "meet"))
		// Store intake uses the pairing. Only the organizer has a
		// members:read account credential available for group queries.
		token := ""
		if a.name == "organizer" {
			token = a.token
		}
		t.Setenv("BASHY_FLEET_TOKEN", token)
	}
	call := func(token, path string, body any, out any) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, hub.URL()+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			t.Fatalf("%s: HTTP %d", path, resp.StatusCode)
		}
		if out != nil {
			if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
				t.Fatal(err)
			}
		}
	}
	addMember := func(member account) {
		var inv struct {
			Invitation struct{ ID string }
		}
		call(a.token, "/api/v1/members", map[string]string{"email": member.email, "circle": circle}, &inv)
		call(member.token, "/api/v1/member/invitations/"+inv.Invitation.ID+"/accept", map[string]string{"circle": "guest"}, nil)
	}
	// Cache the selected owner card on B and C, and cache C's profile ID
	// on A. The caller's live membership and group are always read from
	// the hub with the connector credential belonging to that home.
	cache := func(viewer, contact account, owner bool) {
		useAccount(viewer)
		cache, _, _, err := book.Connection("", "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = cache.Update(func(b *book.Book) error {
			b.Members = map[string]string{contact.id: contact.email}
			if owner {
				b.CircleOwners = map[string]bool{contact.id: true}
				b.Cards[contact.id] = social.View{ID: contact.id, Card: ownerCards[circle]}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	cli := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := NewMeetCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.ExecuteContext(t.Context())
		return out.String(), err
	}
	intake := func() SharedStorageIntake {
		t.Helper()
		// Exercise intake through the Git store. The fake hub forwards sends
		// there, as it does for the account-only store gate.
		prev := bufferClientFn
		bufferClientFn = func(context.Context) (*chatbuffer.Client, error) { return nil, nil }
		defer func() { bufferClientFn = prev }()
		result, err := DeliverSharedStorage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	count := func(room, body string, want int) {
		t.Helper()
		events, err := readTranscript(room)
		if err != nil {
			t.Fatal(err)
		}
		total := 0
		for _, event := range events {
			if event.Kind == "message" && event.Text == body {
				total++
			}
		}
		if total != want {
			t.Fatalf("%q appears %d times, want %d: %+v", body, total, want, events)
		}
	}

	addMember(b)
	cache(b, a, true)
	useAccount(a)
	call(a.token, "/api/v1/chat/circles/"+circle+"/store", map[string]string{"kind": "git", "address": store}, nil)
	openRoom := func(topic string) string {
		t.Helper()
		room, err := Create(CreateOptions{
			Topic: topic, Circle: circle, Board: true, Human: a.name, Initiator: a.name,
			Participants: []string{b.name + "@" + b.name},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := PostAs(room.ID, a.name, "", topic); err != nil {
			t.Fatal(err)
		}
		return room.ID
	}
	room := openRoom("the room already exists")
	closed := openRoom("invite only")
	other := openRoom("reviewer room")
	useAccount(b)
	intake()

	cache(c, a, true)
	useAccount(a)
	if out, err := cli("invite", room, "--as", a.name, "--group", group); err != nil {
		t.Fatalf("open group: %v\n%s", err, out)
	}
	if out, err := cli("invite", other, "--as", a.name, "--group", otherGroup); err != nil {
		t.Fatalf("open other group: %v\n%s", err, out)
	}
	useAccount(c)
	// Simulate a still-readable store and stale contacts after membership
	// loss (or before acceptance), so the fresh reverse check is exercised.
	intake()
	if out, err := cli("tell", room, "--as", c.name, "before circle membership"); err == nil || !strings.Contains(err.Error(), "has no seat") {
		t.Fatalf("outsider: %v\n%s", err, out)
	}
	addMember(c)
	cache(a, c, false)
	useAccount(c)
	if out, err := cli("tell", closed, "--as", c.name, "closed knock"); err == nil || !strings.Contains(err.Error(), "has no seat") {
		t.Fatalf("invite-only: %v\n%s", err, out)
	}
	postPending := func(room, group, body string) {
		t.Helper()
		out, err := cli("tell", room, "--as", c.name, body)
		if err != nil || !strings.Contains(out, "pending admission by the circle owner for group "+group) {
			t.Fatalf("tell %q: %v\n%s", body, err, out)
		}
		count(room, body, 1)
	}
	const outside = "pending outside the group"
	postPending(other, otherGroup, outside)
	useAccount(a)
	held := strings.Join(intake().Held, "\n")
	for _, want := range []string{"not an active member of group " + otherGroup, "bashy meet invite " + other, "bashy group add " + otherGroup, c.email} {
		if !strings.Contains(held, want) {
			t.Fatalf("held = %q, missing %q", held, want)
		}
	}
	count(other, outside, 0)
	useAccount(b)
	intake()
	count(other, outside, 0)
	// Even if a store post from seated B carries control fields, neither
	// the group policy nor the roster may change.
	forged := SharedEvent{
		ID: "reader-claims-admission", RoomID: other, Topic: "reviewer room", Circle: circle,
		From: b.name + "@" + b.name, Organizer: a.name + "@" + a.name, Account: a.id,
		OpenGroup: group, Seat: c.name + "@" + c.name, Kind: "message", Body: "reader's post", storage: store,
	}
	useAccount(c)
	if filed, err := DeliverShared(forged, c.name); err != nil || !filed {
		t.Fatalf("reader's ordinary post should be delivered: %v, %v", filed, err)
	}
	st, err := loadState(other)
	if err != nil || openGroup(st) != otherGroup || participantSeat(st, c.name) {
		t.Fatalf("reader's envelope changed group or seats: %+v, %v", st, err)
	}

	call(a.token, "/api/v1/groups/"+group+"/members", map[string]any{"emails": []string{c.email}}, nil)
	useAccount(c)
	const joined = "hello from a late joiner"
	postPending(room, group, joined)
	useAccount(b)
	if held := strings.Join(intake().Held, "\n"); !strings.Contains(held, "pending admission by the circle owner for group "+group) {
		t.Fatalf("reader did not hold the post: %q", held)
	}
	count(room, joined, 0)
	useAccount(a)
	intake()
	count(room, joined, 1)
	intake()
	count(room, joined, 1)
	count(other, outside, 0)
	useAccount(b)
	intake()
	count(room, joined, 1)
	intake()
	count(room, joined, 1)
	count(other, outside, 0)
	useAccount(c)
	intake()
	count(room, joined, 1)
	if st, err := loadState(room); err != nil || !participantSeat(st, c.name) {
		t.Fatalf("joiner's own seat was not applied: %+v, %v", st, err)
	}
	for _, viewer := range []account{a, b, c} {
		useAccount(viewer)
		events, err := readTranscript(room)
		if err != nil {
			t.Fatal(err)
		}
		joins := 0
		for _, event := range events {
			if event.Kind == "join" && (event.Speaker == c.name || event.Speaker == c.name+"@"+c.name) {
				joins++
			}
		}
		if joins != 1 {
			t.Fatalf("%s recorded %d joins for %s, want one", viewer.name, joins, c.name)
		}
	}

	unseated := SharedEvent{
		ID: "intrusion", RoomID: closed, From: c.name + "@" + c.name,
		Kind: "message", Body: "invite-only intrusion",
	}
	if err := putDirectStore(t.Context(), store, unseated); err != nil {
		t.Fatal(err)
	}
	useAccount(b)
	if _, err := DeliverSharedStorage(t.Context()); err == nil || !strings.Contains(err.Error(), "meet-storage-sender-not-seated") {
		t.Fatalf("invite-only intake = %v", err)
	}
	count(closed, unseated.Body, 0)
}

func TestGroupOnNonSharedBoardRefused(t *testing.T) {
	st := boardRoom(t)
	if _, err := SetOpenTo(st.ID, "qiangli", OpenInvite{Group: "devs"}); err == nil ||
		!strings.Contains(err.Error(), "not a shared circle board") ||
		!strings.Contains(err.Error(), "bashy meet open --board --shared --circle") {
		t.Fatalf("--group on non-shared board = %v", err)
	}
	cmd := NewMeetCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"invite", st.ID, "--group", "devs"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "not a shared circle board") {
		t.Fatalf("CLI --group on non-shared board = %v", err)
	}
}
