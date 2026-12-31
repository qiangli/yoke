package bus

import (
	"os"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

func TestMemberAtWorkKeepsItsMailAfterItsSprintsEnded(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	old := role.SprintSeats
	t.Cleanup(func() { role.SprintSeats = old })
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 1, Owner: "orchid", Ended: true}, {Number: 2, Owner: "orchid", Ended: true}}, nil
	}
	if to, _, err := sprintForward("orchid"); err == nil {
		t.Fatalf("mail to nobody went to %q", to)
	}
	card := room.Card{ID: "orchid-1", Nick: "orchid", PID: os.Getpid(), CtlSock: "sock"}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	if to, _, err := sprintForward("orchid"); err == nil {
		t.Fatalf("a meeting session took the mail: %q", to)
	}
	card.Caps = []string{room.CapInboxDelivery}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	if to, _, err := sprintForward("orchid"); err != nil || to != "orchid" {
		t.Fatalf("%q %v", to, err)
	}
}
