package meet

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qiangli/yoke/pkg/agentmem"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/userprefs"
	// Register the host steward role when Meet runs as a standalone adapter.
	_ "github.com/qiangli/yoke/pkg/steward"
)

func relayDMAddress(raw string) string {
	name := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if strings.EqualFold(name, "steward") {
		return "steward"
	}
	if strings.EqualFold(name, "assistant") {
		return "assistant"
	}
	return canonAgent(raw)
}

func roleDMRoomName(human, role string) string {
	name := "dm-" + human + "-" + role
	if slugify(name) == name {
		return name
	}
	// Room slugs collapse punctuation and truncate long names. Preserve a
	// distinct address when either transformation would lose information.
	hash := sha256.Sum256([]byte(human))
	prefix := slugify(human)
	return fmt.Sprintf("dm-%s-%x-%s", strings.TrimRight(prefix[:min(len(prefix), 20)], "-"), hash[:8], role)
}

func openRoleDM(role, human string) (*State, *agentmem.Store, error) {
	store, err := roleDMMemory(human, role)
	if err != nil {
		return nil, nil, err
	}
	st, err := EnsurePermanentRoom(roleDMRoomName(human, role), CreateOptions{
		Topic: "DM with " + role, Human: human, Initiator: human,
		NoSecretary: true, dmRole: role,
	})
	if err != nil {
		return nil, nil, err
	}
	index, err := store.LoadIndex()
	if err != nil {
		return nil, nil, err
	}
	if !slices.Contains(index.Rooms, st.ID) {
		index.Rooms = append(index.Rooms, st.ID)
		index.UpdatedAt = nowFn()
		if err := store.SaveIndex(index); err != nil {
			return nil, nil, err
		}
	}
	return st, store, nil
}

// roleDMHuman is the person a role chat belongs to. Windows names an account
// PC\name; the PC is always this one, so the chat goes by the name alone.
func roleDMHuman(human string) string {
	return strings.TrimSpace(human[strings.LastIndexByte(human, '\\')+1:])
}

func roleDMMemory(human, role string) (*agentmem.Store, error) {
	key, err := agentmem.ParseKey("dm:" + human + ":" + role)
	if err != nil {
		// A memory key takes plain letters only. A name with a space or
		// another alphabet gets a key of its own, made from the whole name.
		hash := sha256.Sum256([]byte(human))
		key, err = agentmem.ParseKey(fmt.Sprintf("dm:name-%x:%s", hash[:16], role))
	}
	if err != nil {
		return nil, err
	}
	return agentmem.Open("", key)
}

// stewardStartRemedy is the exact remedy a private steward chat posts when
// the role cannot be started: the one command that starts it by hand, or the
// service unit that keeps it running.
const stewardStartRemedy = "Run `bashy steward start` to start the steward, or enable the steward service unit so it starts automatically."

// roleHolderUnavailableError reports that a role has no holder and could not
// be lazily started, so the caller can reply in the chat instead of failing.
type roleHolderUnavailableError struct {
	role  string
	cause error
}

func (e *roleHolderUnavailableError) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("meet: no agent currently holds the %s role (%v). %s", e.role, e.cause, stewardStartRemedy)
	}
	return fmt.Sprintf("meet: no agent currently holds the %s role. %s", e.role, stewardStartRemedy)
}

func (e *roleHolderUnavailableError) Unwrap() error { return e.cause }

// roleNoHolderReply is the in-chat reply for an unavailable role holder.
func roleNoHolderReply(role string, cause error) string {
	return (&roleHolderUnavailableError{role: role, cause: cause}).Error()
}

func roleDMTurnTarget(role string) (string, error) {
	// The shared permanent room names the AGENT serving the role (steward
	// start/switch set it). The seat on the board names whoever CLAIMED it,
	// which can be the operator's shell or another session, not an agent a
	// turn can run on. Found in the sprint 776 real-agent test: the private
	// chat went to the claimer and failed with "agent CLI not found".
	if holder := permanentRoleRoomHolder(role); holder != "" {
		return canonAgent(holder), nil
	}
	holder, ok := bus.RoleHolderFor(role)
	if !ok {
		return "", fmt.Errorf("meet: no agent currently holds the %s role", role)
	}
	return canonAgent(strings.TrimSpace(holder)), nil
}

// permanentRoleRoomHolder is the role holder recorded in the role's shared
// permanent room, or "" when the room does not exist or nobody holds it.
// Read-only: it never creates the room.
func permanentRoleRoomHolder(role string) string {
	role = strings.ToLower(strings.TrimSpace(role))
	config, ok, err := configuredPermanentRoom(role)
	if err != nil || !ok {
		return ""
	}
	sessions, err := listSessions()
	if err != nil {
		return ""
	}
	for _, st := range sessions {
		if st.Permanent && st.Name == config.Name && st.DMRole == "" {
			return strings.TrimSpace(st.RoleHolders[role])
		}
	}
	return ""
}

// lazyStartRoleHolder applies the shared permanent room's lazy-start policy
// to a role-keyed private chat: resolve the configured permanent room for
// the role, then let ensurePermanentRoleStarted invoke the host hook and
// verify the new holder.
func lazyStartRoleHolder(ctx context.Context, role string) (string, error) {
	config, ok, err := configuredPermanentRoom(role)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("meet: no permanent room is configured for @%s", role)
	}
	shared, err := EnsurePermanentRoom(config.Name, CreateOptions{
		Topic: config.Topic, Agenda: config.Agenda, Out: OutStore,
		Secretary: config.Secretary, SecretaryBand: config.SecretaryBand, Board: config.Board,
	})
	if err != nil {
		return "", err
	}
	return ensurePermanentRoleStarted(ctx, shared, strings.ToLower(strings.TrimSpace(role)))
}

// ensureRoleDMTarget resolves the current holder of a role, lazily starting
// it through the host hook when nobody holds it yet.
func ensureRoleDMTarget(ctx context.Context, role string) (string, error) {
	if holder, err := roleDMTurnTarget(role); err == nil {
		return holder, nil
	}
	holder, err := lazyStartRoleHolder(ctx, role)
	if err != nil {
		// A host hook may claim the seat on the board without recording it
		// in the shared room; the board holder is delivery enough.
		if boardHolder, berr := roleDMTurnTarget(role); berr == nil {
			return boardHolder, nil
		}
		return "", &roleHolderUnavailableError{role: role, cause: err}
	}
	return canonAgent(strings.TrimSpace(holder)), nil
}

type roleDMBriefSource struct {
	agentmem.HandoffSource
	roomID string
	events []Event
}

func (s roleDMBriefSource) RoomTail(id string, turns, maxBytes int) (string, error) {
	// Only the room already opened for this human and role is in scope.
	if id != s.roomID {
		return "", nil
	}
	retracted := make(map[string]bool)
	for _, event := range s.events {
		if event.Kind == "retraction" {
			retracted[event.Retracts] = true
		}
	}
	var lines []string
	for i := len(s.events) - 1; i >= 0 && len(lines) < turns && maxBytes > 0; i-- {
		event := s.events[i]
		if event.Kind != "human" && event.Kind != "agent-mail" && event.Kind != "message" || retracted[event.TS.Format(time.RFC3339Nano)] {
			continue
		}
		line := event.Speaker + ": " + normalizeTurnText(event.Text)
		if len(line) > maxBytes {
			end := maxBytes
			for end > 0 && !utf8.RuneStart(line[end]) {
				end--
			}
			line = line[:end]
		}
		lines = append(lines, line)
		maxBytes -= len(line) + 1
	}
	slices.Reverse(lines)
	return strings.Join(lines, "\n"), nil
}

// An unsteerable live holder receives its turn through the unified inbox.
// Assemble the same private prompt at read time without copying it into mail
// history or the room transcript.
func briefRoleDMInbox(id, reader string, events []Event, directed []UnreadRecord) error {
	if !slices.ContainsFunc(directed, func(r UnreadRecord) bool {
		return r.Event.Kind == "human" && (r.Event.To == "steward" || r.Event.To == "assistant")
	}) {
		return nil
	}
	st, err := loadState(id)
	if err != nil || st.DMRole == "" {
		return nil
	}
	holder, err := roleDMTurnTarget(st.DMRole)
	if err != nil || !sameAgent(reader, holder) {
		return nil
	}
	store, err := roleDMMemory(st.Human, st.DMRole)
	if err != nil {
		return err
	}
	for i := range directed {
		r := &directed[i]
		if r.Event.Kind != "human" || r.Event.To != st.DMRole {
			continue
		}
		brief, err := agentmem.Brief(store, roleDMBriefSource{roomID: id, events: events[:r.Seq-1]})
		if err != nil {
			return err
		}
		prefs := userprefs.StartTextFor(st.Human)
		if prefs != "" {
			prefs += "\n"
		}
		r.Event.Text = brief + prefs + role.DeliveryBrief + r.Event.Text
	}
	return nil
}
