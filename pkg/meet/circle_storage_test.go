package meet_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/social"
)

func TestCircleStorageRoomResolution(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_MEET_DEPTH", "")
	t.Setenv("BASHY_AGENT", "")
	t.Setenv("BASHY_API_KEY", "")
	box := cloudboxfake.New(t)
	const owner = "owner@example.invalid"
	token := box.AddOwner(owner)
	t.Setenv("BASHY_CLOUDBOX_URL", box.URL())
	t.Setenv("BASHY_FLEET_TOKEN", token)

	const address = "https://store.example.invalid/example.git"
	box.SeedProfile(owner, social.Profile{ID: "owner-profile", Visibility: social.VisibilityMembers, Cards: map[string]social.Card{
		"team": {Links: []string{address + "#bashy-circle-storage=team"}},
	}})
	for _, tc := range []struct {
		name  string
		seats []string
	}{
		{name: "circle board", seats: []string{"first@host-one", "second@host-two", "third@host-three"}},
		{name: "group board", seats: []string{"first@host-one", "second@host-two"}},
		{name: "room of two", seats: []string{"first@host-one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			room, err := meet.Create(meet.CreateOptions{
				Topic: tc.name, Circle: "team", Board: true, Human: "owner",
				Participants: tc.seats,
			})
			if err != nil {
				t.Fatal(err)
			}
			saved, _, err := meet.Room(room.ID)
			if err != nil || saved.Storage != address || !saved.Shared || saved.Session != "" {
				t.Fatalf("saved circle board = %+v, %v", saved, err)
			}
		})
	}

	open := func(circle string) error {
		cmd := meet.NewMeetCmd()
		cmd.SetArgs([]string{"open", "--board", "--shared", "--circle", circle, "--topic", "fixture", "--dry-run"})
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		return cmd.ExecuteContext(t.Context())
	}
	if err := open("team"); err != nil {
		t.Fatal(err)
	}
	if err := open("missing"); err == nil || !strings.Contains(err.Error(), social.StorageMissing) ||
		!strings.Contains(err.Error(), "bashy fix-hub-storage 'missing'") {
		t.Fatalf("missing circle store error = %v", err)
	}
}

func TestPrivateProfileCannotOpenOrDiscoverMemberStores(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_MEET_DEPTH", "")
	t.Setenv("BASHY_AGENT", "")
	t.Setenv("BASHY_API_KEY", "")
	hub := cloudboxfake.New(t)
	const email = "owner@example.invalid"
	const address = "https://store.example.invalid/team.git"
	token := hub.AddOwner(email)
	t.Setenv("BASHY_CLOUDBOX_URL", hub.URL())
	t.Setenv("BASHY_FLEET_TOKEN", token)
	profile := social.Profile{ID: "p-owner", Visibility: social.VisibilityMembers, Cards: map[string]social.Card{
		"team": {Links: []string{address + "#bashy-circle-storage=team"}},
	}}
	hub.SeedProfile(email, profile)
	if _, err := meet.Create(meet.CreateOptions{Topic: "Existing member room", Circle: "team", Board: true, Human: "alice", Participants: []string{"visitor@another-host"}}); err != nil {
		t.Fatal(err)
	}
	profile.Visibility = social.VisibilityPrivate
	hub.SeedProfile(email, profile)

	cmd := meet.NewMeetCmd()
	cmd.SetArgs([]string{"open", "--board", "--shared", "--circle", "team", "--topic", "fixture", "--dry-run"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), social.StorageMissing) {
		t.Errorf("meet open --circle team: %v", err)
	}
	if stores := contacts.CircleStorageAddresses(); len(stores) != 0 {
		t.Errorf("discovered member stores on private profile: %v", stores)
	}
	// An already-open member mirror is still polled on a private profile:
	// intake visits the room's store exactly as on a members profile. Only
	// discovery of new member stores is refused. Configure a missing Git
	// binary so the poll attempt fails loudly instead of hanging on clone.
	t.Setenv("PATH", t.TempDir())
	polled := func(held string) bool { return strings.HasPrefix(held, meet.StoreNotSynced) }
	if intake, err := meet.DeliverSharedStorage(t.Context()); intake.Delivered != 0 || err != nil || !slices.ContainsFunc(intake.Held, polled) {
		t.Errorf("private profile skipped its own member mirror: %d, %v", intake.Delivered, err)
	}
	peer := book.Recipient{ID: "p-visitor"}
	cache, err := book.Open("", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Update(func(b *book.Book) error {
		b.Members = map[string]string{peer.ID: "visitor@example.invalid"}
		b.Circles = map[string]string{peer.ID: "team"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := meet.SendContactChat(t.Context(), peer, "contact chat"); err == nil || !strings.Contains(err.Error(), social.StorageMissing) {
		t.Errorf("contact chat on private profile: %v", err)
	}
	if _, err := meet.SendVisitorQuestion(t.Context(), "fixture-app", peer, "visitor question"); err == nil || !strings.Contains(err.Error(), social.StorageMissing) {
		t.Errorf("visitor room on private profile: %v", err)
	}
}
