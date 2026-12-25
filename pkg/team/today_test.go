package team

import (
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"os"
	"strings"
	"testing"
	"time"
)

func TestTodayLiveSeat(t *testing.T) {
	l := Link{Role: Role{Holder: "seat"}, Liveness: role.LivenessLapsed}
	c := room.Card{ID: "manual", Member: "seat", CtlSock: "s"}
	if displaySeat(l, []room.Card{c}).Liveness != role.LivenessLive || displaySeat(l, []room.Card{c, c}).Liveness != role.LivenessLapsed || l.Liveness != role.LivenessLapsed {
		t.Fatal(l)
	}
	l.instance = "another"
	if displaySeat(l, []room.Card{c}).Liveness != role.LivenessLapsed {
		t.Fatal("instance mismatch")
	}
	fixture(t)
	c.PID = os.Getpid()
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 9, Holder: "seat", Liveness: role.LivenessLapsed}}, nil
	}
	out := run(t, "show", "--scope", "sprint:9", "--json")
	if !strings.Contains(out, "live") {
		t.Fatal(out)
	}
	g, err := loadGraph(time.Now())
	if err != nil || !g["conductor:9"].Liveness.Takeable() {
		t.Fatal(g, err)
	}
}
