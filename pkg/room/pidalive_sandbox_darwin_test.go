package room

import (
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A vendor's sandbox forbids signals to processes outside it. The launcher out
// there is found by the one lookup made for it, and by nothing else.
func TestLaunchOutOfReachInsideSandbox(t *testing.T) {
	if s := os.Getenv("ROOM_TEST_LAUNCHER"); s != "" {
		launcher, _ := strconv.Atoi(s)
		launch, err := LaunchesOutOfReach()
		ids := func(cards []Card) string {
			var ids []string
			for _, c := range cards {
				ids = append(ids, c.ID)
			}
			slices.Sort(ids)
			return strings.Join(ids, " ")
		}
		if err != nil || ids(launch) != "proven unchecked" {
			t.Fatalf("launches: %+v %v, want the proven and the unchecked one", launch, err)
		}
		for _, c := range launch {
			if c.PID != launcher || (c.ID == "proven") != (c.HarnessStart != "") {
				t.Errorf("got %+v", c)
			}
		}
		if live, err := PeekMembers(); err != nil || len(live) != 0 {
			t.Fatalf("other callers now see %+v %v", live, err)
		}
		if _, err := Members(); err != nil { // this one prunes
			t.Fatal(err)
		}
		if again, _ := LaunchesOutOfReach(); ids(again) != "proven unchecked" {
			t.Fatalf("after pruning: %+v, want both kept: the unchecked one still bars the name of a launch further up", again)
		}
		all, _ := allCards()
		if got := ids(all); got != "ended ended2 proven unchecked" {
			t.Fatalf("after pruning: %s, want only the card of the reused pid gone", got)
		}
		return
	}
	const profile = "(version 1)(allow default)(deny signal)(allow signal (target same-sandbox))"
	if out, err := exec.Command("/usr/bin/sandbox-exec", "-p", profile, "/usr/bin/true").CombinedOutput(); err != nil {
		t.Skipf("no sandbox can be started here, as inside another one: %v %s", err, out)
	}
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	me := os.Getpid()
	start, ok := PIDStart(me)
	if !ok {
		t.Fatal("no birth time for this process")
	}
	dir, err := membersDir()
	if err != nil {
		t.Fatal(err)
	}
	for id, holder := range map[string]string{"proven": start, "unchecked": "", "reused": "another time", "ended": "", "ended2": start} {
		agent := start
		if strings.HasPrefix(id, "ended") {
			agent = "earlier"
		}
		line := `{"id":"` + id + `","pid":` + strconv.Itoa(me) + `,"holder_start":` + strconv.Quote(holder) + `,"harness_pid":` + strconv.Itoa(me) + `,"harness_start":` + strconv.Quote(agent) + `,"member":"x"}`
		if err := os.WriteFile(memberPath(dir, id), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, os.Args[0], "-test.run", "^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), "ROOM_TEST_LAUNCHER="+strconv.Itoa(me))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
