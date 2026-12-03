package meet

import (
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/agentmem"
)

const sphereDMSource RoomRelaySource = "sphere"

// RecordSphereDM appends to the contact's private steward room. It leaves the
// event undirected so neither the generic inbox nor Meet can start a turn.
func RecordSphereDM(contact, id, text string, reply bool) error {
	human := dmChannelHuman("sphere", contact)
	st, _, err := openRoleDM("steward", human)
	if err != nil {
		return err
	}
	dir, err := storeDir(st.ID)
	if err != nil {
		return err
	}
	unlock, err := lockAppend(dir)
	if err != nil {
		return err
	}
	defer unlock()
	origin := RoomRelayOrigin{Source: sphereDMSource, RequestID: id}
	event := Event{Round: st.Round, Speaker: human, Kind: "human", Role: string(RoleHuman),
		Text: sanitizeTurn(text), TS: nowFn(), Relay: &origin}
	if reply {
		event.Speaker, event.Kind, event.Role = "steward", "message", string(RoleParticipant)
	}
	events, err := readRoomTranscript(st.ID)
	if err != nil {
		return err
	}
	for _, previous := range events {
		if previous.Relay != nil && *previous.Relay == origin && previous.Speaker == event.Speaker {
			if previous.Text != event.Text {
				return errRoomRelayConflict
			}
			return nil
		}
	}
	return writeEventLocked(dir, event)
}

// SphereDMBrief reads only the named contact's role memory and transcript.
func SphereDMBrief(contact string) (string, error) {
	st, store, err := openRoleDM("steward", dmChannelHuman("sphere", contact))
	if err != nil {
		return "", err
	}
	events, err := readRoomTranscript(st.ID)
	if err != nil {
		return "", err
	}
	brief, err := agentmem.Brief(store, roleDMBriefSource{roomID: st.ID, events: events})
	if err != nil {
		return "", fmt.Errorf("meet: open sphere DM brief: %w", err)
	}
	return strings.TrimSpace(brief), nil
}
