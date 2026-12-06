package meet

import "testing"

func TestSharedRosterAcceptsLeadingAtOnRemoteSeat(t *testing.T) {
	sf := sessionFlags{shared: true, circle: "team", participants: []string{"@seat@remote-fixture"}}
	if got := sf.splitAttendees(); len(got) != 1 || got[0] != "seat@remote-fixture" || len(sf.participants) != 0 {
		t.Fatalf("attendees = %v, agents = %v", got, sf.participants)
	}
}
