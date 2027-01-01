package meet

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/team"
)

// The local chat room of today-chat's first cut (INTERFACE.md): a To/Cc
// roster fixed at creation in which only the To line answers the sender's
// posts. No facilitator, no secretary, no DM store, no live contact: a room
// agent's turn is a separate local turn built from the room's own transcript
// (A-235 through A-243).

// createChatRoom always opens a NEW local chat room for one To/Cc composition
// and one human. Follow-ups continue via the room's ID; a new composition
// never reuses an existing room, even with identical To/Cc and topic.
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
	participants := append(append([]string(nil), to...), cc...)
	topic := strings.TrimSpace(opts.Topic)
	if topic == "" {
		topic = strings.Join(to, ", ")
		if len(cc) > 0 {
			topic += " (cc: " + strings.Join(cc, ", ") + ")"
		}
	}
	now := nowFn()
	cwd, _ := os.Getwd()
	st := &State{
		Room: assignRoom(), Topic: topic,
		Participants: participants,
		ChatTo:       append([]string(nil), to...),
		ChatCc:       append([]string(nil), cc...),
		Human:        human, Initiator: human,
		Status: "open", Cwd: cwd, Out: OutStore,
		TurnTimeout: "20m", Created: now,
	}
	if err := st.Validate(); err != nil {
		return nil, err
	}
	id, dir, err := allocateChatRoomID(topic, now)
	if err != nil {
		return nil, err
	}
	st.ID = id
	if err := st.save(); err != nil {
		_ = os.Remove(dir)
		return nil, err
	}
	return st, nil
}

// allocateChatRoomID generates a fresh unique session id for a new local chat
// room and atomically reserves its store directory so back-to-back opens —
// even within the same second, under a fixed clock, or with identical topic
// and roster — never collide or overwrite an existing room.
func allocateChatRoomID(topic string, now time.Time) (string, string, error) {
	base, err := baseDir()
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", "", err
	}
	prefix := fmt.Sprintf("%s-%s-", now.Format("2006-01-02"), slugify(topic))
	for i := 0; i < 32; i++ {
		var rnd [6]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return "", "", fmt.Errorf("meet: allocate chat room id: %w", err)
		}
		id := prefix + hex.EncodeToString(rnd[:])
		dir := filepath.Join(base, id)
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			return id, dir, nil
		}
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return "", "", err
	}
	return "", "", fmt.Errorf("meet: could not allocate a unique chat room id")
}

// chatTeamMembers returns the actual local team roster (matching /api/team),
// excluding arbitrary fleet agents that are not members of this team.
func chatTeamMembers() ([]team.Member, error) {
	current, _, err := team.TeamMemberList()
	if err != nil {
		return nil, fmt.Errorf("meet: load team roster: %w", err)
	}
	var roster []team.Member
	for _, work := range team.GroupWork(current) {
		m := work.Member
		if !m.Bench && !m.Working() && len(m.Seats) == 0 {
			continue
		}
		if strings.TrimSpace(m.Name) == "" {
			continue
		}
		roster = append(roster, m)
	}
	return roster, nil
}

// resolveTeamMember matches a typed member name (canonical name or nickname)
// against this computer's actual team roster and returns its canonical name.
func resolveTeamMember(raw string, roster []team.Member) (string, bool) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if trimmed == "" {
		return "", false
	}
	canon := canonAgent(trimmed)
	for _, m := range roster {
		if strings.EqualFold(m.Name, canon) || strings.EqualFold(m.Name, trimmed) {
			return m.Name, true
		}
		if m.Nick != "" && strings.EqualFold(m.Nick, trimmed) {
			return m.Name, true
		}
	}
	return "", false
}

// parseChatRoster canonicalizes and validates a chat room's mail lines: every
// name must belong to this team's actual roster, at least one To is required,
// duplicates collapse to one addressee, To and Cc are disjoint, and one To
// with no Cc is refused as the direct chat it is — the 1:1 conversation keeps
// its own path (A-235, A-242).
func parseChatRoster(to, cc []string) ([]string, []string, error) {
	roster, err := chatTeamMembers()
	if err != nil {
		return nil, nil, err
	}
	resolveLine := func(names []string) ([]string, error) {
		var out []string
		seen := map[string]bool{}
		for _, raw := range names {
			trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
			if trimmed == "" {
				continue
			}
			member, ok := resolveTeamMember(trimmed, roster)
			if !ok {
				return nil, fmt.Errorf("meet: %q is not a member of this team — choose members from your team list (`bashy team show`)", trimmed)
			}
			if err := routableSeat(member); err != nil {
				return nil, err
			}
			key := seatIdentityKey(member)
			if seen[key] {
				continue // a repeated name is one addressee, not two
			}
			seen[key] = true
			out = append(out, member)
		}
		return out, nil
	}
	// Team validation first, before single-To redirect, so any unknown name or
	// registered agent outside this team is rejected as a nonmember rather than
	// redirected to a 1:1 direct chat.
	to, err = resolveLine(to)
	if err != nil {
		return nil, nil, err
	}
	cc, err = resolveLine(cc)
	if err != nil {
		return nil, nil, err
	}
	if len(to) == 0 {
		if len(cc) > 0 {
			return nil, nil, fmt.Errorf("meet: a chat room needs at least one To name; Cc only names readers")
		}
		return nil, nil, fmt.Errorf("meet: a chat room needs at least one To name")
	}
	for _, name := range cc {
		for _, addressee := range to {
			if seatIdentityKey(name) == seatIdentityKey(addressee) {
				return nil, nil, fmt.Errorf("meet: %s is in both To and Cc — a Cc name only reads; put it in one line", name)
			}
		}
	}
	if len(to) == 1 && len(cc) == 0 {
		return nil, nil, fmt.Errorf("meet: one To with no Cc is a direct chat, not a room — keep the 1:1 with %s (bashy meet dm %s)", to[0], to[0])
	}
	return to, cc, nil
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

// chatCcRefusal is the refusal returned when a Cc reader tries to answer in a
// chat room (A-236, A-242): Cc agents are not asked and their answers are not
// taken.
func chatCcRefusal(st *State, who string) error {
	return wrongModeError{cause: fmt.Errorf(
		"meet: %s is in Cc (reads only) in room %s — its answers are not taken",
		who, st.roomRef())}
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
