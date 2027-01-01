package meet

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// The local chat room of today-chat's first cut (INTERFACE.md): a To/Cc
// roster fixed at creation in which only the To line answers the sender's
// posts. No facilitator, no secretary, no DM store, no live contact: a room
// agent's turn is a separate local turn built from the room's own transcript
// (A-235 through A-243).

// createChatRoom opens — or reuses — the local chat room for one To/Cc
// composition and one human. The same open composition returns the same room
// so a follow-up continues it; a different composition never reuses a room.
func createChatRoom(opts CreateOptions) (*State, error) {
	to, cc, err := parseChatRoster(opts.ChatTo, opts.ChatCc)
	if err != nil {
		return nil, err
	}
	human := strings.TrimSpace(opts.Human)
	if human == "" {
		// The loopback/CLI caller; a transport that AUTHENTICATED its caller
		// sets opts.Human, and the handler refuses an unnamed vouch before
		// this is reached.
		human = humanName()
	}
	if st := reuseChatRoom(human, to, cc); st != nil {
		return st, nil
	}
	participants := append(append([]string(nil), to...), cc...)
	topic := strings.TrimSpace(opts.Topic)
	if topic == "" {
		topic = strings.Join(to, ", ")
		if len(cc) > 0 {
			topic += " (cc: " + strings.Join(cc, ", ") + ")"
		}
	}
	cwd, _ := os.Getwd()
	st := &State{
		ID: newID(topic, nowFn()), Room: assignRoom(), Topic: topic,
		Participants: participants,
		ChatTo:       append([]string(nil), to...),
		ChatCc:       append([]string(nil), cc...),
		Human:        human, Initiator: human,
		Status: "open", Cwd: cwd, Out: OutStore,
		TurnTimeout: "20m", Created: nowFn(),
	}
	if err := st.Validate(); err != nil {
		return nil, err
	}
	if err := st.save(); err != nil {
		return nil, err
	}
	return st, nil
}

// parseChatRoster canonicalizes and validates a chat room's mail lines: every
// name must be a registered team member, at least one To is required,
// duplicates collapse to one addressee, To and Cc are disjoint, and one To
// with no Cc is refused as the direct chat it is — the 1:1 conversation keeps
// its own path (A-235, A-242).
func parseChatRoster(to, cc []string) ([]string, []string, error) {
	canon := func(names []string) []string {
		var out []string
		seen := map[string]bool{}
		for _, name := range names {
			name = canonAgent(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "@")))
			if name == "" {
				continue
			}
			key := seatIdentityKey(name)
			if seen[key] {
				continue // a repeated name is one addressee, not two
			}
			seen[key] = true
			out = append(out, name)
		}
		return out
	}
	to, cc = canon(to), canon(cc)
	// Team validation first, so a name that is no member is reported as that
	// rather than as a direct chat with somebody who does not exist.
	for _, name := range append(append([]string(nil), to...), cc...) {
		if err := routableSeat(name); err != nil {
			return nil, nil, err
		}
	}
	if len(to) == 0 {
		if len(cc) > 0 {
			return nil, nil, fmt.Errorf("meet: a chat room needs at least one To name; Cc only names readers")
		}
		return nil, nil, fmt.Errorf("meet: a chat room needs at least one To name")
	}
	if len(to) == 1 && len(cc) == 0 {
		return nil, nil, fmt.Errorf("meet: one To with no Cc is a direct chat, not a room — keep the 1:1 with %s (bashy meet dm %s)", to[0], to[0])
	}
	for _, name := range cc {
		for _, addressee := range to {
			if seatIdentityKey(name) == seatIdentityKey(addressee) {
				return nil, nil, fmt.Errorf("meet: %s is in both To and Cc — a Cc name only reads; put it in one line", name)
			}
		}
	}
	return to, cc, nil
}

// reuseChatRoom finds the OPEN chat room this human already owns with exactly
// this To/Cc composition, so a follow-up on the same roster continues one
// room. A closed room is never reused, and neither is a different roster.
func reuseChatRoom(human string, to, cc []string) *State {
	sessions, err := openRooms()
	if err != nil {
		return nil
	}
	for _, s := range sessions {
		if s.Status != "open" || !s.chat() {
			continue
		}
		if strings.TrimSpace(s.Human) == "" || !strings.EqualFold(strings.TrimSpace(s.Human), human) {
			continue
		}
		if sameChatLine(s.ChatTo, to) && sameChatLine(s.ChatCc, cc) {
			return s
		}
	}
	return nil
}

// sameChatLine compares two mail lines as multisets of seats: the order a
// caller typed names in does not change which room the composition names.
func sameChatLine(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	counts := map[string]int{}
	for _, name := range a {
		counts[seatIdentityKey(name)]++
	}
	for _, name := range b {
		key := seatIdentityKey(name)
		counts[key]--
		if counts[key] < 0 {
			return false
		}
	}
	return true
}

// chatTurnTargets resolves the seats that answer one person's message in a
// chat room: the distinct names of its To line, in line order. A name that is
// not in the room's To line — a Cc reader, an outsider — is never asked, and
// a name that repeats answers once, not once per copy (A-237).
func chatTurnTargets(st *State, ev Event) []string {
	var out []string
	seen := map[string]bool{}
	for _, name := range append([]string{ev.To}, ev.AlsoTo...) {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		seat, ok := resolveParticipantSeat(st, name)
		if !ok || !containsFold(st.ChatTo, seat) {
			continue // a Cc name only reads; it is never asked
		}
		key := seatIdentityKey(seat)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, seat)
	}
	return out
}

// chatFailedNote is the ONE note a chat room records when addressees fail to
// answer (A-243): the names and the fact — never the failure's text, which
// can carry a CLI banner or a path into a room other members read.
func chatFailedNote(failed []string) string {
	sort.Strings(failed)
	return strings.Join(failed, ", ") + " did not answer this message: its turn stopped."
}

// chatRosterFixed is the refusal every roster verb answers for a chat room.
func chatRosterFixed(st *State) error {
	return wrongModeError{cause: fmt.Errorf(
		"meet: room %s is a chat room — its To/Cc roster is fixed at creation; open a new room with the lines you want",
		st.roomRef())}
}

// chatRoomFloorRefusal is the refusal every floor-driving verb answers for a
// chat room: only the To line answers the sender's posts, so no round, poll,
// ask or one-agent address may start a turn (A-236, A-237).
func chatRoomFloorRefusal(st *State, what string) error {
	return wrongModeError{cause: fmt.Errorf(
		"meet: room %s is a chat room — only its To line answers its sender's posts, so nobody can %s here. Post with: bashy meet tell %s -- \"...\"",
		st.roomRef(), what, st.roomRef())}
}
