package meet

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qiangli/yoke/pkg/agentmem"
	"github.com/qiangli/yoke/pkg/bus"
	// Register the host steward role when Meet runs as a standalone adapter.
	_ "github.com/qiangli/yoke/pkg/steward"
)

func relayDMAddress(raw string) string {
	name := strings.TrimPrefix(strings.TrimSpace(raw), "@")
	if strings.EqualFold(name, "steward") {
		return "steward"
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

func roleDMMemory(human, role string) (*agentmem.Store, error) {
	key, err := agentmem.ParseKey("dm:" + human + ":" + role)
	if err != nil {
		return nil, err
	}
	return agentmem.Open("", key)
}

func roleDMTurnTarget(role string) (string, error) {
	holder, ok := bus.RoleHolderFor(role)
	if !ok {
		return "", fmt.Errorf("meet: no agent currently holds the %s role", role)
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
		if event.Kind != "human" && event.Kind != "message" || retracted[event.TS.Format(time.RFC3339Nano)] {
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
		return r.Event.Kind == "human" && r.Event.To == "steward"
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
		r.Event.Text = brief + r.Event.Text
	}
	return nil
}
