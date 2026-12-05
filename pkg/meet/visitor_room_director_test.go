package meet

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social"
)

func TestVisitorRoomIntakeAuthenticatesAdminAndCircle(t *testing.T) {
	const (
		serving = "serving-profile"
		admin   = "admin-profile"
		app     = "site"
		circle  = serving + "/team"
		store   = "https://store.example.invalid/circle.git"
	)
	membership := chatMembership{
		self: social.Profile{ID: admin},
		book: book.Book{
			Members:      map[string]string{serving: "owner@example.invalid"},
			CircleOwners: map[string]bool{serving: true},
			Cards: map[string]social.View{serving: {
				ID: serving, Card: social.Card{Links: []string{store + "#bashy-circle-storage=team"}},
			}},
		},
	}
	event := SharedEvent{
		ID: "request-1", RoomID: visitorRoomPrefix + chatHash(app, circle, serving, admin),
		Roster: []string{serving, admin}, From: serving, To: admin, Kind: "message", Body: "question",
		ChatCircle: circle, VisitorApp: app, storage: store,
	}
	if local, err := membership.authorizeVisitorRoom(&event); err != nil || !local {
		t.Fatalf("valid admin intake = local %v err %v", local, err)
	}
	forged := event
	forged.To = "steward"
	forged.Roster = []string{serving, "steward"}
	if local, err := membership.authorizeVisitorRoom(&forged); err != nil || local {
		t.Fatalf("forged agent addressee = local %v err %v", local, err)
	}
	wrongRoom := event
	wrongRoom.RoomID = visitorRoomPrefix + "forged"
	if local, err := membership.authorizeVisitorRoom(&wrongRoom); err == nil || local {
		t.Fatalf("forged room id = local %v err %v", local, err)
	}
}

// A public visitor question must land in an ordinary shared circle room, not
// the contact-chat channel the director walks. This pins both halves of that
// boundary: the admin can read the addressed stored message, while a director
// with dispatch enabled starts nothing.
func TestVisitorRoomMessageStartsNoDirectorHarness(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BASHY_MEET_DIR", filepath.Join(root, "meet"))
	t.Setenv("BASHY_HOME", filepath.Join(root, "home"))
	t.Setenv("BASHY_STEWARD_DIR", filepath.Join(root, "steward"))
	t.Setenv("BASHY_AGENT", "genie")
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/genie@owner")

	oldAgents, oldPeople := registeredAgentFn, registeredPersonFn
	registeredAgentFn = func(string) (fleet.Agent, bool) { return fleet.Agent{}, false }
	registeredPersonFn = func(name string) bool { return name == "serving-profile" || name == "admin-profile" }
	t.Cleanup(func() { registeredAgentFn, registeredPersonFn = oldAgents, oldPeople })

	event := SharedEvent{
		ID: "visitor-request-1", RoomID: visitorRoomPrefix + "fixture", Topic: "Visitor questions",
		Roster: []string{"serving-profile", "admin-profile"},
		From:   "serving-profile", To: "admin-profile", Kind: "message",
		Body: "visitor question stored as quoted data", At: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC),
		ChatCircle: "serving-profile/team", VisitorApp: "site",
		storage: "https://store.example.invalid/circle.git",
	}
	filed, err := DeliverShared(event, "admin-host")
	if err != nil || !filed {
		t.Fatalf("deliver visitor room message = %v, %v", filed, err)
	}
	room, _, err := Room(event.RoomID)
	if err != nil {
		t.Fatal(err)
	}
	if room.ContactChat != nil || len(room.Participants) != 0 {
		t.Fatalf("visitor room became contact chat or seated agents: contact=%+v participants=%v", room.ContactChat, room.Participants)
	}
	if len(room.Observers) != 2 {
		t.Fatalf("visitor room people = %v, want serving seat and admin only", room.Observers)
	}
	directed, other, _, _, err := UnreadRecords(room.ID, "admin-profile", 0)
	if err != nil || len(directed) != 1 || len(other) != 0 {
		t.Fatalf("admin meet read = directed %+v other %+v err %v", directed, other, err)
	}
	if got := directed[0].Event; got.Speaker != "serving-profile" || got.To != "admin-profile" || got.Text != event.Body {
		t.Fatalf("admin message = %+v", got)
	}

	cfg, err := saveDirectorConfig("codex", "director-model")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Identity = "genie"
	if _, err := writeDirectorConfig(cfg); err != nil {
		t.Fatal(err)
	}
	directorTestSeat(t, "genie", "live")
	calls := 0
	oldHarness := directorRunHarness
	directorRunHarness = func(context.Context, string, string) (directorHarnessTurn, error) {
		calls++
		return directorHarnessTurn{}, nil
	}
	t.Cleanup(func() { directorRunHarness = oldHarness })
	results, err := DirectorInboxPass(t.Context(), "genie")
	if err != nil || len(results) != 0 || calls != 0 {
		t.Fatalf("visitor room director pass = results %+v calls %d err %v", results, calls, err)
	}
}
