package bus

import (
	"testing"

	"github.com/qiangli/yoke/pkg/room"
)

// inner (pid 30, started by 20) runs below outer (pid 15, started by 10).
func nestedLaunch(innerStart string) ([]room.Card, func(func(int) bool) int) {
	cards := []room.Card{
		{ID: "o", PID: 10, HolderStart: "born", HarnessPID: 15, HarnessStart: "born", Member: "outer"},
		{ID: "i", PID: 20, HolderStart: "born", HarnessPID: 30, HarnessStart: innerStart, Member: "inner"},
	}
	return cards, func(f func(int) bool) int {
		for _, pid := range []int{40, 30, 20, 15, 10} {
			if f(pid) {
				return pid
			}
		}
		return 0
	}
}

func TestUnprovenLaunchNamesNobody(t *testing.T) {
	old := pidStart
	t.Cleanup(func() { pidStart = old })
	for _, c := range []struct {
		name, start string
		readable    bool
		want        string
	}{
		{"proven", "born", true, "inner"},
		{"no birth time recorded", "", true, ""},
		{"birth time not readable now", "born", false, ""},
		{"neither", "", false, ""},
		{"the pid of an ended agent", "earlier", true, "outer"},
	} {
		pidStart = func(pid int) (string, bool) {
			if pid == 30 && !c.readable {
				return "", false
			}
			return "born", true
		}
		cards, walk := nestedLaunch(c.start)
		if name, ok := launchedAs(cards, walk); name != c.want || ok != (c.want != "") {
			t.Errorf("%s: got %q %v, want %q", c.name, name, ok, c.want)
		}
	}
	cards, walk := nestedLaunch("born")
	stray := cards[1]
	stray.ID, stray.PID = "s", 90 // a second record, by a launcher that is no ancestor
	for _, twice := range [][]room.Card{append(cards[:2:2], stray), append([]room.Card{stray}, cards...)} {
		if name, ok := launchedAs(twice, walk); name != "inner" || !ok {
			t.Errorf("with a second record: got %q %v", name, ok)
		}
	}
	elsewhere := func(f func(int) bool) int { // the launcher is no ancestor
		if f(30) {
			return 30
		}
		return 0
	}
	if name, ok := launchedAs(cards, elsewhere); ok {
		t.Errorf("launched as %q by a process that is no ancestor", name)
	}
}
