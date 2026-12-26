package team

import (
	"os"
	"testing"

	"github.com/qiangli/yoke/pkg/room"
)

func TestSeatSessionProcess(t *testing.T) {
	const pin = "1b48ac73-a409-4eea-8251-b250bb6472ad"
	pid := os.Getpid()
	start, ok := room.PIDStart(pid)
	if !ok || start == "" {
		t.Skip("no process start time")
	}
	anchor := room.Card{ID: "instance:" + pin, Nick: "manager", PID: pid, HolderStart: start}
	term := room.Card{ID: "manager", PID: pid, HolderStart: start, CtlSock: "control"}
	for _, cards := range [][]room.Card{{anchor, term}, {term, anchor}} {
		if got, ok := SeatSession("manager", pin, cards); !ok || got.ID != term.ID || got.CtlSock != term.CtlSock {
			t.Error("did not resolve the terminal")
		}
	}
	for name, change := range map[string]func(*room.Card, *room.Card){
		"missing instance":      func(a, b *room.Card) { a.ID = "instance:other" },
		"different instance":    func(a, b *room.Card) { b.Instance = "other" },
		"same name new process": func(a, b *room.Card) { b.PID = os.Getppid() },
		"no control socket":     func(a, b *room.Card) { b.CtlSock = ""; b.Mode = "weave" },
		"no start":              func(a, b *room.Card) { a.HolderStart = ""; b.HolderStart = "" },
		"stale terminal":        func(a, b *room.Card) { b.HolderStart = "old" },
		"stale claim":           func(a, b *room.Card) { a.HolderStart = "old" },
		"reused pid":            func(a, b *room.Card) { a.HolderStart = "old"; b.HolderStart = "old" },
		"dead process":          func(a, b *room.Card) { a.PID = 0; b.PID = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			a, b := anchor, term
			change(&a, &b)
			if _, ok := SeatSession("manager", pin, []room.Card{a, b}); ok {
				t.Error("resolved an unproved terminal")
			}
		})
	}
	combined := term
	combined.Instance = pin
	if _, ok := SeatSession("manager", pin, []room.Card{combined}); !ok {
		t.Error("live combined card")
	}
	combined.HolderStart = "old"
	if _, ok := SeatSession("manager", pin, []room.Card{combined}); ok {
		t.Error("stale combined card")
	}
	other := term
	other.ID = "second"
	if _, ok := SeatSession("manager", pin, []room.Card{anchor, term, other}); ok {
		t.Error("ambiguous terminal")
	}
}
