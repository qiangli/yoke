package meet

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
)

// groupHub builds a fake hub where alice owns circle "team" with active
// members bob and carol, and group "devs" containing only bob. It wires the
// GroupMember seam to the real pkg/social hub check, so the meet tests run
// against the fake hub with no network beyond it.
func groupHub(t *testing.T) {
	t.Helper()
	box := cloudboxfake.New(t)
	owner := box.AddOwner("alice@example.com")
	bob := box.AddOwner("bob@example.com")
	carol := box.AddOwner("carol@example.com")
	do := func(tok, method, path string, body any) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, box.URL()+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		if resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s: %d %v", method, path, resp.StatusCode, m)
		}
		return m
	}
	addMember := func(invitee, email string) {
		inv := do(owner, http.MethodPost, "/api/v1/members", map[string]any{"email": email, "circle": "team", "notify": false})
		invID := inv["invitation"].(map[string]any)["id"].(string)
		do(invitee, http.MethodPost, "/api/v1/member/invitations/"+invID+"/accept", map[string]string{"circle": "guest"})
	}
	addMember(bob, "bob@example.com")
	addMember(carol, "carol@example.com")
	do(owner, http.MethodPost, "/api/v1/groups/devs/members", map[string]any{"emails": []string{"bob@example.com"}})

	emails := map[string]string{"bob": "bob@example.com", "carol": "carol@example.com"}
	prev := GroupMember
	GroupMember = func(circle, group, account string) bool {
		name := strings.TrimSpace(strings.TrimPrefix(account, "@"))
		if n, _, ok := strings.Cut(name, "@"); ok {
			name = n
		}
		email, ok := emails[name]
		if !ok && strings.Contains(name, "@") {
			email = name
		}
		if email == "" {
			return false
		}
		yes, err := (&social.Client{BaseURL: box.URL(), Token: owner}).IsGroupCircleMember(context.Background(), circle, group, email)
		return err == nil && yes
	}
	t.Cleanup(func() { GroupMember = prev })
}

func groupBoard(t *testing.T) *State {
	t.Helper()
	st := boardRoom(t)
	st.Shared, st.Circle = true, "team"
	st.Participants = []string{"opencode"}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := SetOpenTo(st.ID, "qiangli", OpenInvite{Group: "devs"}); err != nil {
		t.Fatalf("open to group: %v", err)
	}
	reloaded, err := loadState(st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.OpenTo == nil || reloaded.OpenTo.Group != "devs" || reloaded.OpenTo.describe() != "group devs" {
		t.Fatalf("OpenTo = %+v", reloaded.OpenTo)
	}
	return reloaded
}

func TestGroupOpenLateJoinerPostsAndJoinsOnce(t *testing.T) {
	groupHub(t)
	st := groupBoard(t)
	if _, err := PostAs(st.ID, "bob", "", "late joiner here"); err != nil {
		t.Fatalf("group member must self-seat on first post: %v", err)
	}
	if _, err := PostAs(st.ID, "bob", "", "second post"); err != nil {
		t.Fatal(err)
	}
	reloaded, _ := loadState(st.ID)
	count := 0
	for _, p := range reloaded.Participants {
		if p == "bob" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("bob seated %d times: %v", count, reloaded.Participants)
	}
	events, _ := readTranscript(st.ID)
	joins := 0
	for _, e := range events {
		if e.Kind == "join" && e.Speaker == "bob" {
			joins++
		}
	}
	if joins != 1 {
		t.Fatalf("join recorded %d times: %+v", joins, events)
	}
}

func TestGroupOpenNonMemberRefusedWithCauseAndFix(t *testing.T) {
	groupHub(t)
	st := groupBoard(t)
	_, err := PostAs(st.ID, "carol", "", "let me in")
	if err == nil || !strings.Contains(err.Error(), "group devs") ||
		!strings.Contains(err.Error(), "bashy meet invite "+st.ID+" carol") {
		t.Fatalf("non-member refusal = %v", err)
	}
	reloaded, _ := loadState(st.ID)
	if participantSeat(reloaded, "carol") {
		t.Fatalf("carol was seated: %v", reloaded.Participants)
	}
}

func TestGroupOpenInviteOnlyDefaultStillRefuses(t *testing.T) {
	groupHub(t)
	st := boardRoom(t)
	st.Shared, st.Circle = true, "team"
	st.Participants = []string{"opencode"}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := PostAs(st.ID, "bob", "", "knock"); err == nil ||
		!strings.Contains(err.Error(), "has no seat") {
		t.Fatalf("invite-only board must refuse: %v", err)
	}
}

func TestGroupOnNonSharedBoardRefused(t *testing.T) {
	st := boardRoom(t) // board, but not shared and no circle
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

func TestGroupSharedIntakeSelfSeatsMemberAndRefusesOthers(t *testing.T) {
	groupHub(t)
	st := newSharedBoard(t)
	st.Circle = "team"
	st.OpenTo = &OpenInvite{Group: "devs"}
	st.Storage = "fixture-store"
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	ev := SharedEvent{ID: "g1", RoomID: st.ID, From: "bob@remote-host", Body: "hello from bob", storage: "fixture-store"}
	if filed, err := DeliverShared(ev, "local-host"); err != nil || !filed {
		t.Fatalf("group member envelope = %t, %v", filed, err)
	}
	reloaded, _ := loadState(st.ID)
	if !containsFold(reloaded.attendees(), "bob@remote-host") {
		t.Fatalf("bob not seated after intake: %v", reloaded.attendees())
	}
	ev2 := SharedEvent{ID: "g2", RoomID: st.ID, From: "carol@remote-host", Body: "hello from carol", storage: "fixture-store"}
	if filed, err := DeliverShared(ev2, "local-host"); filed || err == nil ||
		!strings.Contains(err.Error(), "meet-storage-sender-not-seated") {
		t.Fatalf("non-member envelope = %t, %v", filed, err)
	}
	reloaded, _ = loadState(st.ID)
	if containsFold(reloaded.attendees(), "carol@remote-host") {
		t.Fatalf("carol was seated: %v", reloaded.attendees())
	}
}
