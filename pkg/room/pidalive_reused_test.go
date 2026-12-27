//go:build !windows

package room

import (
	"os"
	"testing"
)

// A dead holder's pid can be taken over by a process of somebody else. Such a
// card must stay reclaimable. Pid 1 stands in for that process.
func TestCardOfReusedForeignPidIsNotLive(t *testing.T) {
	if mine, _ := processOwner(1); mine || os.Geteuid() == 0 {
		t.Skip("pid 1 is this account's")
	}
	for _, start := range []string{"", "another time"} {
		if c := (Card{ID: "x", PID: 1, HolderStart: start}); cardAlive(c) || heldOutOfReach(c) {
			t.Fatalf("a card on a stranger's pid is held (start %q)", start)
		}
	}
}
