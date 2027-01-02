package meet

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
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
	st := &State{
		Kind: roomKindChat,
		Room: assignRoom(), Topic: topic,
		Participants: participants,
		ChatTo:       append([]string(nil), to...),
		ChatCc:       append([]string(nil), cc...),
		Human:        human, Initiator: human,
		Status: "open", Out: OutStore,
		TurnTimeout: "20m", Created: now,
	}
	if err := st.Validate(); err != nil {
		return nil, err
	}
	id, dir, err := allocateChatRoomID(topic, now)
	if err != nil {
		return nil, err
	}
	workDir, err := prepareGroupWorkDir(id)
	if err != nil {
		_ = os.Remove(dir)
		return nil, err
	}
	st.ID = id
	st.Cwd = workDir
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
// against this computer's actual team roster and returns the matched member.
func resolveTeamMember(raw string, roster []team.Member) (team.Member, bool) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
	if trimmed == "" {
		return team.Member{}, false
	}
	canon := canonAgent(trimmed)
	for _, m := range roster {
		if strings.EqualFold(m.Name, canon) || strings.EqualFold(m.Name, trimmed) {
			return m, true
		}
		if m.Nick != "" && strings.EqualFold(m.Nick, trimmed) {
			return m, true
		}
	}
	return team.Member{}, false
}

// isOpencodeChatMember reports whether m uses the opencode tool, checking
// team.Member.Tool and canonical catalog metadata for registered agents rather
// than name substrings (TEMP-LIMIT A-257).
func isOpencodeChatMember(m team.Member) bool {
	tool := strings.TrimSpace(m.Tool)
	if tool == "" {
		if a, ok := registeredAgentFn(m.Name); ok {
			tool = strings.TrimSpace(a.Tool)
		}
	}
	if tool == "" {
		return false
	}
	if t, ok := fleet.New().Tool(tool); ok && strings.TrimSpace(t.Name) != "" {
		tool = strings.TrimSpace(t.Name)
	}
	return strings.EqualFold(tool, "opencode")
}

// parseChatRoster canonicalizes and validates a chat room's mail lines: every
// name must belong to this team's actual roster, at least one To is required,
// duplicates collapse to one addressee, To and Cc are disjoint, one To with no
// Cc is refused as the direct chat it is (A-235, A-242), and members using
// opencode are excluded from group To and Cc (TEMP-LIMIT A-257).
func parseChatRoster(to, cc []string) ([]string, []string, error) {
	roster, err := chatTeamMembers()
	if err != nil {
		return nil, nil, err
	}
	resolveLine := func(names []string) ([]team.Member, error) {
		var out []team.Member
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
			if err := routableSeat(member.Name); err != nil {
				return nil, err
			}
			key := seatIdentityKey(member.Name)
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
	toMembers, err := resolveLine(to)
	if err != nil {
		return nil, nil, err
	}
	ccMembers, err := resolveLine(cc)
	if err != nil {
		return nil, nil, err
	}
	if len(toMembers) == 0 {
		if len(ccMembers) > 0 {
			return nil, nil, fmt.Errorf("meet: a chat room needs at least one To name; Cc only names readers")
		}
		return nil, nil, fmt.Errorf("meet: a chat room needs at least one To name")
	}
	for _, ccMember := range ccMembers {
		for _, toMember := range toMembers {
			if seatIdentityKey(ccMember.Name) == seatIdentityKey(toMember.Name) {
				return nil, nil, fmt.Errorf("meet: %s is in both To and Cc — a Cc name only reads; put it in one line", ccMember.Name)
			}
		}
	}
	if len(toMembers) == 1 && len(ccMembers) == 0 {
		return nil, nil, fmt.Errorf("meet: one To with no Cc is a direct chat, not a room — keep the 1:1 with %s (bashy meet dm %s)", toMembers[0].Name, toMembers[0].Name)
	}
	for _, m := range append(append([]team.Member(nil), toMembers...), ccMembers...) {
		if isOpencodeChatMember(m) {
			return nil, nil, fmt.Errorf("meet: %s uses opencode, which is currently unavailable for group To and Cc — keep the 1:1 direct chat with %s (bashy meet dm %s)", m.Name, m.Name, m.Name)
		}
	}
	toNames := make([]string, len(toMembers))
	for i, m := range toMembers {
		toNames[i] = m.Name
	}
	ccNames := make([]string, len(ccMembers))
	for i, m := range ccMembers {
		ccNames[i] = m.Name
	}
	return toNames, ccNames, nil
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

// chatTimeoutNote is the room note recorded when a group participant runs out
// of its per-turn time limit (A-260).
func chatTimeoutNote(names []string) string {
	sort.Strings(names)
	return strings.Join(names, ", ") + " did not answer (took too long)"
}

// chatCcRefusal is the refusal returned when a Cc reader tries to answer in a
// chat room (A-236, A-242): Cc agents are not asked and their answers are not
// taken.
func chatCcRefusal(st *State, who string) error {
	return wrongModeError{cause: fmt.Errorf(
		"meet: %s is in Cc (no answer) in room %s — its answers are not taken",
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

// ChatRoom reports whether ref names one of the owner's conversations: a
// local group chat room, a private chat, or a room whose state cannot be
// read (fail closed). Only a readable meeting, sprint or board room is not
// one. A host uses it to put its conversation decision in front of a room
// route.
func ChatRoom(ref string) bool {
	st, err := roomOf(strings.TrimSpace(ref))
	if err != nil {
		return true
	}
	return st.DMRole != "" || stateRequiresGroupReadOnly(st)
}

// mentionRe finds @name in a person's message: an @ that does not follow a
// letter, digit or address character, so an e-mail address (ada@example.com)
// is never an @name.
var mentionRe = regexp.MustCompile(`(?:^|[^\p{L}\p{N}_.@+\-/])@([\p{L}\p{N}][\p{L}\p{N}_.\-]*)`)

// mentionNick is the name people see for a seat (Sasha), from the fleet's
// labels; a variable so a test can name its fixtures.
var mentionNick = func() func(string) string {
	labels := fleet.Labels()
	return func(seat string) string { return labels(seat).Nick }
}

// chatMentions answers the seats a person's message names with @name, in
// order and once each, and the names that are no one who answers in this
// group, or more than one. A name is the agent id or the name people see,
// in any case. Only the To line can be called: the owner dropped Cc, so a
// Cc reader named with @ stays text (A-274).
func chatMentions(st *State, text string) (seats, unknown []string) {
	found := mentionRe.FindAllStringSubmatch(text, -1)
	if len(found) == 0 {
		return nil, nil
	}
	nick := mentionNick()
	seen := map[string]bool{}
	for _, m := range found {
		name := strings.TrimRight(m[1], ".-")
		if name == "" {
			continue
		}
		var matches []string
		for _, p := range st.ChatTo {
			if fleet.SameMember(p, canonAgent(name)) || strings.EqualFold(p, name) || strings.EqualFold(strings.TrimSpace(nick(p)), name) {
				if !containsFold(matches, p) {
					matches = append(matches, p)
				}
			}
		}
		if len(matches) != 1 {
			if key := "?" + strings.ToLower(name); !seen[key] {
				seen[key] = true
				unknown = append(unknown, name)
			}
			continue
		}
		if key := seatIdentityKey(matches[0]); !seen[key] {
			seen[key] = true
			seats = append(seats, matches[0])
		}
	}
	return seats, unknown
}

// chatAddressFor is the addressee line of one person's message: the To
// members it names with @name when it names any, otherwise the room's fixed
// To line. An unknown @name stays text.
func (s *State) chatAddressFor(text string) (string, []string) {
	if seats, _ := chatMentions(s, text); len(seats) > 0 {
		return seats[0], append([]string(nil), seats[1:]...)
	}
	return s.chatAddressLine()
}
