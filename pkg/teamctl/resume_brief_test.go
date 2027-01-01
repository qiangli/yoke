package teamctl

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestResumeBriefOnlyForOwnerFacingRoles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_PRINCIPAL", "dhnt:person/owner")
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	old := team.StewardMember
	steward := "orchid"
	team.StewardMember = func(time.Time) string { return steward }
	t.Cleanup(func() { team.StewardMember = old })
	check := func(a teamrun.Agent, want bool) {
		t.Helper()
		a.Note = "prior note"
		for _, text := range []string{welcome(a), resumeBrief(a, a.Note)} {
			if strings.Contains(text, role.DeliveryBrief) != want || !strings.Contains(text, a.Note) {
				t.Errorf("%s wanted role brief %v: %s", a.Name, want, text)
			}
		}
	}
	assistant := teamrun.Agent{Name: "fern", Rank: teamrun.Assistant}
	stewardAgent := teamrun.Agent{Name: steward, Rank: teamrun.Steward, Kind: "steward"}
	check(assistant, false)
	check(stewardAgent, true)
	for _, next := range []string{"fern", "willow"} {
		cmd := team.NewTeamCmd()
		cmd.SetArgs([]string{"assign", "assistant", "--to", next})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		check(assistant, next == "fern")
		check(teamrun.Agent{Name: next, Kind: "interactive", Rank: teamrun.Worker}, true)
		check(teamrun.Agent{Name: "delegate", Kind: "interactive", Rank: teamrun.Worker}, false)
		check(teamrun.Agent{Name: next, Kind: "oneshot", Rank: teamrun.Worker}, false)
	}
	// The live card's member supersedes a display name that happens to
	// match the holder. Only consult the exact process recorded in the snapshot.
	if err := room.Join(room.Card{ID: "window", Nick: "willow", Member: "delegate", Mode: "interactive", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave("window") })
	card, ok := room.PeekMember("window")
	if !ok || card.HolderStart == "" {
		t.Fatal("missing fixture window")
	}
	check(teamrun.Agent{ID: card.ID, PID: card.PID, Start: card.HolderStart, Name: card.Nick, Rank: teamrun.Assistant}, false)
	const instance = "ae8a7a01-7caa-4a0c-8326-557793c2e8ba"
	cmd := team.NewTeamCmd()
	cmd.SetArgs([]string{"assign", "assistant", "--to", "instance/" + instance})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	check(assistant, false)
	assistant.MailInstance = instance
	check(assistant, true)
	check(teamrun.Agent{Name: assistant.Name, Kind: "interactive", Rank: teamrun.Worker, MailInstance: instance}, true)
	check(teamrun.Agent{Name: assistant.Name, Kind: "interactive", Rank: teamrun.Worker, MailInstance: "a9c731bc-ea24-4762-bf6b-58bafc8589a4"}, false)
	steward = "basil"
	check(stewardAgent, false)
	check(teamrun.Agent{Name: steward, Kind: "interactive", Rank: teamrun.Worker}, true)
}
