package meet

import (
	"bytes"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/social/card"
)

// TestAccountOnlyPostReachesOutpostThroughStore is the sandbox end-to-end
// named by story 178911fdf359 (and the assistant-seat assertion of
// 63edc3dd9e7d): an account-only member posts through the fake hub, the
// forwarder writes the post into the circle's bare Git store, and the
// owner's outpost intake sees it exactly once. No network: the hub is the
// in-process fake and the store is a local bare repository.
func TestAccountOnlyPostReachesOutpostThroughStore(t *testing.T) {
	fetchStoresEveryPass(t) // each step writes the store, then reads it at once
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_CAPABILITY_DIR", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_AGENT", "")
	t.Setenv("BASHY_API_KEY", "")
	t.Setenv("BASHY_CLOUDBOX_URL", "")
	t.Setenv("BASHY_FLEET_TOKEN", "")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "Fixture")
	t.Setenv("GIT_AUTHOR_EMAIL", "fixture@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Fixture")
	t.Setenv("GIT_COMMITTER_EMAIL", "fixture@example.invalid")
	fleettest.Ring(t)

	fake := cloudboxfake.New(t)
	fake.EnableChatBuffer()
	const (
		ownerEmail    = "owner@fixture.invalid"
		memberEmail   = "member@fixture.invalid"
		outsiderEmail = "outsider@fixture.invalid"
		circle        = "team"
		roomID        = "room-e2e"
		ownerSeat     = "product@owner-profile"
		memberSeat    = "product@member-profile"
	)
	ownerTok := fake.AddOwner(ownerEmail)
	memberTok := fake.AddOwner(memberEmail)
	outsiderTok := fake.AddOwner(outsiderEmail)
	fake.SeedProfile(ownerEmail, card.Profile{ID: "owner-profile", Visibility: card.VisibilityMembers, Cards: map[string]card.Card{circle: {}}})
	fake.SeedProfile(memberEmail, card.Profile{ID: "member-profile", Visibility: card.VisibilityMembers, Cards: map[string]card.Card{}})
	fake.SeedProfile(outsiderEmail, card.Profile{ID: "outsider-profile", Visibility: card.VisibilityMembers, Cards: map[string]card.Card{}})

	ctx := t.Context()
	call := func(method, path, token string, body, out any) int {
		t.Helper()
		var raw []byte
		if body != nil {
			var err error
			if raw, err = json.Marshal(body); err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, fake.URL()+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if out != nil {
			_ = json.NewDecoder(resp.Body).Decode(out)
		}
		return resp.StatusCode
	}

	// Membership: owner invites the member, the member accepts.
	var inv struct {
		Invitation struct {
			ID string `json:"id"`
		} `json:"invitation"`
	}
	if code := call(http.MethodPost, "/api/v1/members", ownerTok, map[string]string{"email": memberEmail, "circle": circle}, &inv); code != http.StatusCreated || inv.Invitation.ID == "" {
		t.Fatalf("invite = HTTP %d %+v", code, inv)
	}
	if code := call(http.MethodPost, "/api/v1/member/invitations/"+inv.Invitation.ID+"/accept", memberTok, map[string]string{"circle": circle}, nil); code != http.StatusOK {
		t.Fatalf("accept = HTTP %d", code)
	}

	// 1. The owner links a bare Git repository as the circle store on the
	// fake hub, through the same route `bashy member store set` uses
	// (POST /api/v1/chat/circles/{circle}/store, then /store/verify).
	store := filepath.Join(t.TempDir(), "circle.git")
	if _, err := gogit.PlainInit(store, true); err != nil {
		t.Fatal(err)
	}
	var link struct {
		PublicKey string `json:"public_key"`
		Address   string `json:"address"`
	}
	if code := call(http.MethodPost, "/api/v1/chat/circles/"+circle+"/store", ownerTok, map[string]string{"kind": "git", "address": store}, &link); code != http.StatusOK || !strings.HasPrefix(link.PublicKey, "ssh-ed25519 ") || link.Address != store {
		t.Fatalf("store link = HTTP %d %+v", code, link)
	}
	if code := call(http.MethodPost, "/api/v1/chat/circles/"+circle+"/store/verify", ownerTok, nil, nil); code != http.StatusOK {
		t.Fatalf("store verify = HTTP %d", code)
	}

	// The owner's outpost already knows the room, with the member's
	// account seat on its roster; the member has no outpost running.
	st := &State{ID: roomID, Topic: "Account-only e2e", Participants: []string{memberSeat, ownerSeat},
		Board: true, Shared: true, Storage: store, Circle: circle, Status: "open", Cwd: t.TempDir(), Created: time.Now().UTC()}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	prev := SharedStorageAddresses
	SharedStorageAddresses = func() []string { return []string{store} }
	t.Cleanup(func() { SharedStorageAddresses = prev })
	useBuffer(t, nil) // intake reads the Git store; no buffer client here

	// 2. The account-only member posts on their account seat through the
	// hub. The post lands once in the buffer and is forwarded into the
	// bare repository as one store file.
	memberClient := chatbuffer.New(fake.URL(), memberTok)
	if _, err := memberClient.Post(ctx, circle, chatbuffer.Post{Room: roomID, ID: "acct-post-1", From: memberSeat, To: []string{ownerSeat}, Body: "hello from the account seat"}); err != nil {
		t.Fatal(err)
	}
	ownerClient := chatbuffer.New(fake.URL(), ownerTok)
	page, err := ownerClient.Read(ctx, circle, ownerSeat, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Posts) != 1 || page.Posts[0].ID != "acct-post-1" || !page.Posts[0].Stored || page.Posts[0].From != memberSeat {
		t.Fatalf("buffer page = %+v, want one stored post from %s", page.Posts, memberSeat)
	}
	if n := countStorePost(t, store, roomID, "acct-post-1"); n != 1 {
		t.Fatalf("store files for acct-post-1 = %d, want 1", n)
	}

	// 3. The owner's outpost reads the room through shared-storage intake
	// and sees the post exactly once, with its seat.
	intake, err := DeliverSharedStorage(ctx)
	if err != nil || intake.Delivered != 1 {
		t.Fatalf("intake = %+v, %v; want one delivered", intake, err)
	}
	events, err := readRoomTranscript(roomID)
	if err != nil || len(events) != 1 || events[0].Text != "hello from the account seat" || events[0].Speaker != memberSeat {
		t.Fatalf("transcript = %+v, %v; want one post from %s", events, err, memberSeat)
	}
	intake, err = DeliverSharedStorage(ctx)
	if err != nil || intake.Delivered != 0 {
		t.Fatalf("second intake = %+v, %v; want zero redelivered", intake, err)
	}
	if events, _ := readRoomTranscript(roomID); len(events) != 1 {
		t.Fatalf("transcript after second intake = %d events, want 1", len(events))
	}

	// 4. An assistant's post goes through meet's own buffer send path
	// (postToBuffer, the path shared rooms use) with the member's connector
	// credential, and appears once as product@<profile-id>.
	useBuffer(t, memberClient)
	attempted, err := postToBuffer(ctx, SharedEvent{ID: "assistant-post-1", RoomID: roomID, Circle: circle, Topic: "Account-only e2e",
		Roster: []string{memberSeat, ownerSeat}, From: memberSeat, To: ownerSeat, Kind: "message", Body: "assistant hello", At: time.Now().UTC()})
	if !attempted || err != nil {
		t.Fatalf("postToBuffer attempted=%v err=%v, want the post sent through the hub buffer", attempted, err)
	}
	useBuffer(t, nil) // intake reads the Git store again
	if n := countStorePost(t, store, roomID, "assistant-post-1"); n != 1 {
		t.Fatalf("store files for assistant-post-1 = %d, want 1", n)
	}
	intake, err = DeliverSharedStorage(ctx)
	if err != nil || intake.Delivered != 1 {
		t.Fatalf("assistant intake = %+v, %v; want one delivered", intake, err)
	}
	events, err = readRoomTranscript(roomID)
	if err != nil || len(events) != 2 {
		t.Fatalf("transcript = %+v, %v; want account post plus assistant post", events, err)
	}
	seen := 0
	for _, ev := range events {
		if ev.Text == "assistant hello" {
			seen++
			if ev.Speaker != memberSeat {
				t.Fatalf("assistant speaker = %q, want %q", ev.Speaker, memberSeat)
			}
		}
	}
	if seen != 1 {
		t.Fatalf("assistant post seen %d times, want 1", seen)
	}

	// 5. A member who is not in the circle is refused with cause and fix.
	outsiderClient := chatbuffer.New(fake.URL(), outsiderTok)
	_, err = outsiderClient.Post(ctx, circle, chatbuffer.Post{Room: roomID, ID: "outsider-post-1", From: "product@outsider-profile", To: []string{ownerSeat}, Body: "intruder"})
	var hubErr *chatbuffer.Error
	if !chatbuffer.AsError(err, &hubErr) || hubErr.Code != "not_a_member" || !strings.Contains(hubErr.Fix, "bashy member add") {
		t.Fatalf("outsider post error = %v, want not_a_member with bashy member add fix", err)
	}
	if events, _ := readRoomTranscript(roomID); len(events) != 2 {
		t.Fatalf("outsider post changed the transcript: %d events", len(events))
	}
}

// countStorePost counts how many files in the bare store hold one post.
func countStorePost(t *testing.T, store, room, id string) int {
	t.Helper()
	repo, err := gogit.PlainOpen(store)
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		return 0
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		t.Fatal(err)
	}
	tree, err := commit.Tree()
	if err != nil {
		t.Fatal(err)
	}
	want := "rooms/" + room + "/msg/" + id + ".json"
	n := 0
	if err := tree.Files().ForEach(func(f *object.File) error {
		if f.Name == want {
			n++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return n
}
