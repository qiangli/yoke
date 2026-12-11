package meet

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/social/card"
)

// Regression (Sprint 832, 6ff6d72c): a read right after another owner's
// send must see the post. The store fetch window (75673944) let a read skip
// the store fetch for 50 s after a refresh, assuming new posts arrive
// through the hub buffer; with no buffer (or a failed buffer read) the post
// lived only in the store and one immediate `inbox --peek` saw nothing
// (circle-chat e2e: "expected B's inbox to contain ... got 0"; the
// starter-gate harness_question send-then-peek has the same shape). Each
// case runs with the real window: a first pass refreshes the store, the
// other owner sends, and one immediate pass must deliver the post once.
func TestSendThenOneImmediatePeekSeesThePost(t *testing.T) {
	for _, hub := range []string{"no hub credential", "hub without a buffer", "hub unreachable", "hub with a buffer"} {
		t.Run(hub, func(t *testing.T) { sendThenPeek(t, hub) })
	}
}

func sendThenPeek(t *testing.T, hub string) {
	if StoreFetchWindow <= 0 {
		t.Fatal("this test needs the real store fetch window")
	}
	home := t.TempDir()
	for k, v := range map[string]string{
		"HOME": home, "USERPROFILE": home, "BASHY_HOME": home, "XDG_CONFIG_HOME": home,
		"BASHY_MEET_DIR": t.TempDir(), "BASHY_CAPABILITY_DIR": t.TempDir(),
		"BASHY_PRINCIPAL": "", "BASHY_AGENT": "", "BASHY_API_KEY": "", "BASHY_CLOUDBOX_URL": "", "BASHY_FLEET_TOKEN": "",
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": filepath.Join(t.TempDir(), "gitconfig"),
		"GIT_AUTHOR_NAME": "Fixture", "GIT_AUTHOR_EMAIL": "fixture@example.invalid",
		"GIT_COMMITTER_NAME": "Fixture", "GIT_COMMITTER_EMAIL": "fixture@example.invalid",
	} {
		t.Setenv(k, v)
	}
	fleettest.Ring(t)
	clearBufferAbsenceForTest()
	t.Cleanup(clearBufferAbsenceForTest)

	const (
		ownerEmail  = "owner@fixture.invalid"
		memberEmail = "member@fixture.invalid"
		circle      = "team"
		roomID      = "room-peek"
		ownerSeat   = "product@owner-profile"
		memberSeat  = "product@member-profile"
	)
	ctx := t.Context()
	store := filepath.Join(t.TempDir(), "circle.git")
	if _, err := gogit.PlainInit(store, true); err != nil {
		t.Fatal(err)
	}
	fake := cloudboxfake.New(t)
	ownerTok := fake.AddOwner(ownerEmail)
	memberTok := fake.AddOwner(memberEmail)
	var send func(body, id string)
	direct := func(body, id string) {
		ev := SharedEvent{ID: id, RoomID: roomID, Circle: circle, Topic: "Send then peek", Roster: []string{memberSeat, ownerSeat},
			From: memberSeat, To: ownerSeat, Kind: "message", Body: body, At: time.Now().UTC()}
		if err := putDirectStore(ctx, store, ev); err != nil {
			t.Fatal(err)
		}
	}
	switch hub {
	case "no hub credential":
		useBuffer(t, nil)
		send = direct
	case "hub without a buffer":
		useBuffer(t, chatbuffer.New(fake.URL(), ownerTok))
		send = direct
	case "hub unreachable":
		down := httptest.NewServer(http.NotFoundHandler())
		down.Close()
		useBuffer(t, chatbuffer.New(down.URL, ownerTok))
		send = direct
	case "hub with a buffer":
		fake.EnableChatBuffer()
		fake.SeedProfile(ownerEmail, card.Profile{ID: "owner-profile", Visibility: card.VisibilityMembers, Cards: map[string]card.Card{circle: {}}})
		fake.SeedProfile(memberEmail, card.Profile{ID: "member-profile", Visibility: card.VisibilityMembers, Cards: map[string]card.Card{}})
		call := func(path, token string, body, out any) int {
			t.Helper()
			raw, _ := json.Marshal(body)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, fake.URL()+path, bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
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
		var inv struct {
			Invitation struct {
				ID string `json:"id"`
			} `json:"invitation"`
		}
		if code := call("/api/v1/members", ownerTok, map[string]string{"email": memberEmail, "circle": circle}, &inv); code != http.StatusCreated {
			t.Fatalf("invite = HTTP %d", code)
		}
		if code := call("/api/v1/member/invitations/"+inv.Invitation.ID+"/accept", memberTok, map[string]string{"circle": circle}, nil); code != http.StatusOK {
			t.Fatalf("accept = HTTP %d", code)
		}
		if code := call("/api/v1/chat/circles/"+circle+"/store", ownerTok, map[string]string{"kind": "git", "address": store}, nil); code != http.StatusOK {
			t.Fatalf("store link = HTTP %d", code)
		}
		if code := call("/api/v1/chat/circles/"+circle+"/store/verify", ownerTok, nil, nil); code != http.StatusOK {
			t.Fatalf("store verify = HTTP %d", code)
		}
		useBuffer(t, chatbuffer.New(fake.URL(), ownerTok))
		member := chatbuffer.New(fake.URL(), memberTok)
		send = func(body, id string) {
			if _, err := member.Post(ctx, circle, chatbuffer.Post{Room: roomID, ID: id, From: memberSeat, To: []string{ownerSeat}, Body: body}); err != nil {
				t.Fatal(err)
			}
		}
	}

	st := &State{ID: roomID, Topic: "Send then peek", Participants: []string{memberSeat, ownerSeat},
		Board: true, Shared: true, Storage: store, Circle: circle, Status: "open", Cwd: t.TempDir(), Created: time.Now().UTC()}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	prev := SharedStorageAddresses
	SharedStorageAddresses = func() []string { return []string{store} }
	t.Cleanup(func() { SharedStorageAddresses = prev })

	// An earlier read: the store is fetched and its refresh recorded.
	send("before", "peek-post-0")
	if intake, _ := DeliverSharedStorage(ctx); intake.Delivered != 1 {
		t.Fatalf("first pass = %+v; want the earlier post delivered", intake)
	}
	// The other owner sends; one immediate read must see it, once.
	send("just sent", "peek-post-1")
	intake, _ := DeliverSharedStorage(ctx)
	if intake.Delivered != 1 {
		t.Fatalf("%s: immediate read after a send delivered %d (%+v); want the just-sent post", hub, intake.Delivered, intake)
	}
	events, err := readRoomTranscript(roomID)
	seen := 0
	for _, ev := range events {
		if ev.Text == "just sent" {
			seen++
		}
	}
	if err != nil || seen != 1 {
		t.Fatalf("%s: transcript holds the just-sent post %d times (%v); want 1", hub, seen, err)
	}
}
