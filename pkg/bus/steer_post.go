package bus

import (
	"fmt"
	"strings"
)

// A steer inbox holds lines a session types into its own terminal, slash
// commands included. Only the steering path, which checks its caller first,
// may write one; mail to such an address is refused.
var steerInboxes = []string{"chat-steer-", "weave-steer-"}

func steerAddress(to string) bool {
	to = strings.ToLower(strings.TrimLeft(strings.TrimSpace(to), "@"))
	for _, p := range steerInboxes {
		if strings.HasPrefix(to, p) {
			return true
		}
	}
	return false
}

func refuseSteerAddress(to string) error {
	if !steerAddress(to) {
		return nil
	}
	return fmt.Errorf("mb: %s takes no mail; it is a session's own steer queue. Send to the session: bashy mb send SESSION TEXT (list them with bashy chat sessions)", to)
}

// PostSteer queues one line in a session's steer inbox. The caller has checked
// who is steering; the relay types nothing else.
func PostSteer(p Post) error {
	if !steerAddress(p.To) {
		return fmt.Errorf("mb: %q is not a steer inbox", p.To)
	}
	p.Steer = true
	_, err := appendPost(p)
	return err
}
