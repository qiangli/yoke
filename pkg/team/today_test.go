package team

import (
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"testing"
)

func TestTodayLiveSeat(t *testing.T) {
	l := Link{Role: Role{Holder: "seat"}, Liveness: role.LivenessLapsed}
	c := room.Card{ID: "manual", Member: "seat", CtlSock: "s"}
	if displaySeat(l, []room.Card{c}).Liveness != role.LivenessLive || displaySeat(l, []room.Card{c, c}).Liveness != role.LivenessLapsed || l.Liveness != role.LivenessLapsed {
		t.Fatal(l)
	}
}
