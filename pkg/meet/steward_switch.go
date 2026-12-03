package meet

import (
	"context"
	"fmt"
	"strings"
)

// stewardSwitchRole is the permanent role whose backing agent the room owner
// may switch in place.
const stewardSwitchRole = "steward"

// parseStewardSwitch reports whether text is a steward switch command and, if
// so, the requested agent. Accepted forms are `switch AGENT` and
// `switch to AGENT`, optionally led by `@steward`. Anything else — extra
// words, no agent — is ordinary conversation, not a command.
func parseStewardSwitch(text string) (agent string, ok bool) {
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) > 0 && strings.EqualFold(fields[0], "@"+stewardSwitchRole) {
		fields = fields[1:]
	}
	if len(fields) == 0 || !strings.EqualFold(fields[0], "switch") {
		return "", false
	}
	fields = fields[1:]
	if len(fields) > 0 && strings.EqualFold(fields[0], "to") {
		fields = fields[1:]
	}
	if len(fields) != 1 {
		return "", false
	}
	agent = strings.Trim(strings.TrimSpace(fields[0]), "@")
	if agent == "" {
		return "", false
	}
	return agent, true
}

// stewardSwitchRoom reports whether st is a room where the switch command
// applies: the shared permanent steward room, or the role-keyed private chat
// with the steward (DMRole == "steward").
func stewardSwitchRoom(st *State) bool {
	if st == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(st.DMRole), stewardSwitchRole) {
		return true
	}
	return st.Permanent && st.DMRole == "" &&
		strings.EqualFold(strings.TrimSpace(st.Name), stewardSwitchRole)
}

// stewardSwitchAddressed reports whether a message in a qualifying room is
// addressed to @steward: explicitly via its addressee, by leading @steward in
// the text, or implicitly in the role-keyed private chat, whose counterpart
// is the steward by construction.
func stewardSwitchAddressed(st *State, to, text string) bool {
	if strings.EqualFold(strings.TrimSpace(st.DMRole), stewardSwitchRole) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(to, "@")), stewardSwitchRole) {
		return true
	}
	fields := strings.Fields(strings.TrimSpace(text))
	return len(fields) > 0 && strings.EqualFold(fields[0], "@"+stewardSwitchRole)
}

// stewardRoomOwner reports whether who is the room's owner for a privileged
// command. It reuses the human admission check the room already applies to
// the host human (the same comparison requireAdoptionAuthority makes): the
// room's human, or the human who convened it. Agent seats and observers are
// never the owner.
func stewardRoomOwner(st *State, who string) bool {
	if sameHuman(who, st.Human) {
		return true
	}
	return st.initiatorKind() == "human" && sameHuman(who, st.initiatorName())
}

// stewardSwitchOutcome runs the owner gate and the host hook for one switch
// command and returns the reply text to post. The hook runs exactly once, and
// only for the owner on a host that supplied one.
func stewardSwitchOutcome(ctx context.Context, st *State, speaker, agent string) string {
	// Room owner AND host human: a private chat's owner is whoever opened it,
	// so a member signed in through the relay owns their own steward chat but
	// must not drive this host's steward (sprint 780).
	if !stewardRoomOwner(st, speaker) || !isHostHuman(speaker) {
		return fmt.Sprintf("steward switch refused: only the room owner may switch the steward agent; %s is not the owner, so nothing was switched.", strings.TrimSpace(speaker))
	}
	if SwitchPermanentRole == nil {
		return "steward switch refused: switching the steward agent is not supported by this host, so nothing was switched."
	}
	if err := SwitchPermanentRole(WithSwitchReplyRoom(ctx, st.ID), stewardSwitchRole, agent); err != nil {
		return fmt.Sprintf("steward switch to %s failed: %v", agent, err)
	}
	// The hook only STARTS the switch: the incumbent writes its handoff note
	// first, which takes up to minutes. Saying "switched" here reported a
	// success before it happened, and the real failure then went elsewhere
	// (sprint 776 real-agent test). The host posts the outcome to this room.
	return fmt.Sprintf("switching the steward to %s: the current agent is writing its handoff note first. The outcome will be posted here.", agent)
}

type switchReplyRoomKey struct{}

// WithSwitchReplyRoom records the room a switch request came from, for
// SwitchReplyRoom. meet sets it before calling SwitchPermanentRole; hosts use
// it in tests.
func WithSwitchReplyRoom(ctx context.Context, roomID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, switchReplyRoomKey{}, roomID)
}

// SwitchReplyRoom is the id of the room a SwitchPermanentRole request came
// from, so the host can post the switch's outcome where the owner asked.
// Empty when the request did not come from a room.
func SwitchReplyRoom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(switchReplyRoomKey{}).(string)
	return id
}

// postStewardSwitchReply appends the outcome as a reply event from @steward in
// the same room and returns it.
func postStewardSwitchReply(st *State, speaker, agent string, ctx context.Context) (Event, error) {
	text := stewardSwitchOutcome(ctx, st, speaker, agent)
	ev := Event{
		Round: st.Round, Speaker: stewardSwitchRole, Role: string(RoleParticipant),
		Kind: "message", To: strings.TrimSpace(speaker), Text: text, TS: nowFn(),
	}
	if err := AppendEvent(st.ID, ev); err != nil {
		return Event{}, err
	}
	return ev, nil
}
