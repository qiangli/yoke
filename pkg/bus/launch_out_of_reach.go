package bus

import "github.com/qiangli/yoke/pkg/room"

// LaunchedOutOfReach names the agent that this process was launched as when only
// a record tells so whose launcher is outside this agent's sandbox. It is for a
// caller that must know an agent of this host from a stray process and gives it
// nothing by that name: a claim. It is no speaker and no authority, so
// StampAdHocIdentity and ProveCaller do not ask it.
func LaunchedOutOfReach() (string, bool) {
	cards, err := room.LaunchesOutOfReach()
	if err != nil {
		return "", false
	}
	return launchedAs(cards, NearestAncestor)
}

// launchedAs returns the member of the nearest ancestor that has a launch
// record, if the birth time proves the record and its launcher is an ancestor
// too. A record that cannot be proven ends the search: the process may be that
// agent, and is then not the one further up.
func launchedAs(cards []room.Card, walk func(func(int) bool) int) (member string, ok bool) {
	above := func(launcher int) bool {
		return launcher > 1 && walk(func(pid int) bool { return pid == launcher }) != 0
	}
	walk(func(pid int) bool {
		recorded := false
		for _, c := range cards {
			if c.HarnessPID != pid || c.Member == "" {
				continue
			}
			start, known := pidStart(pid)
			if !known || c.HarnessStart == "" {
				member, ok, recorded = "", false, true
				break
			}
			if start == c.HarnessStart {
				recorded = true
				if above(c.PID) { // one agent can have several records
					member, ok = c.Member, true
				}
			}
		}
		return recorded
	})
	return member, ok
}
