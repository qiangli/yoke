package meet_test

import (
	"bytes"
	"strings"
	"testing"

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
