package bus

import (
	"os"
	"testing"
)

// With ParentProcess finding no parent, no ancestry walk climbs past this
// process: a suite run inside an agent session sees what a plain shell sees
// (bashy story 2c0c0c11).
func TestParentProcessSeamStopsTheWalk(t *testing.T) {
	parent := os.Getppid()
	if NearestAncestor(func(pid int) bool { return pid == parent }) == 0 {
		t.Skip("this platform reports no parent process")
	}
	old := ParentProcess
	t.Cleanup(func() { ParentProcess = old })
	ParentProcess = func(int) (int, bool) { return 0, false }
	if got := NearestAncestor(func(pid int) bool { return pid == parent }); got != 0 {
		t.Fatalf("the walk reached the parent %d through a seam that reports none", got)
	}
	if got := NearestAncestor(func(pid int) bool { return pid == os.Getpid() }); got != os.Getpid() {
		t.Fatalf("the walk must still start with this process, got %d", got)
	}
	if ProcessHasAncestor(parent) {
		t.Fatal("ProcessHasAncestor saw the parent")
	}
}
