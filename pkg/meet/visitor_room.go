package meet

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/feed"
)

const visitorRoomPrefix = "visitor-questions-"

var visitorRoomPut = feed.PutGitStoreFile

// SendVisitorQuestion files one message in a dedicated ordinary circle room.
// The two seats are people: the profile serving the site and the selected
// admin. The room is deliberately not a contact chat and has no agent
// participants, so automatic contact-chat dispatch never sees its transcript.
func SendVisitorQuestion(ctx context.Context, app string, admin book.Recipient, text string) (string, error) {
	if err := bus.ValidateCoordinationBody(text); err != nil || strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("visitor room: invalid message")
	}
	membership, err := loadChatMembership(ctx)
	if err != nil {
		return "", err
	}
	circle, address, err := membership.route(admin.ID)
	if err != nil {
		return "", err
	}
	serving, recipient := circle.Self, circle.Peer
	if !book.ValidProfileID(serving) || !book.ValidProfileID(recipient) || serving == recipient {
		return "", fmt.Errorf("visitor room: invalid serving or admin profile")
	}
	roomID := visitorRoomPrefix + chatHash(app, circle.Circle, serving, recipient)
	st, err := ensureVisitorRoom(roomID, address, serving, recipient)
	if err != nil {
		return "", err
	}
	id := bus.NewPostID()
	body := bus.RedactCrossHostSend(text, "room", serving, recipient)
	event := Event{
		Speaker: serving, Role: string(RoleHuman), Kind: "message", To: recipient,
		Text: body, TS: nowFn(), Origin: &EventOrigin{Source: sharedOriginPrefix + id},
	}
	if err := AppendEvent(st.ID, event); err != nil {
		return "", err
	}
	envelope := SharedEvent{
		ID: id, RoomID: st.ID, Topic: st.Topic, Roster: []string{serving, recipient},
		From: serving, To: recipient, Kind: "message", Body: body, At: event.TS,
		ChatCircle: circle.Circle, VisitorApp: app,
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		return st.ID, err
	}
	putCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := visitorRoomPut(putCtx, address, storeMessagePath(st.ID, id), data); err != nil {
		return st.ID, fmt.Errorf("visitor room: post saved locally but circle storage refused it: %w", err)
	}
	return st.ID, nil
}

// authorizeVisitorRoom admits this private-store message only on the named
// admin's own host and re-derives its circle, store and stable room ID from the
// local membership cache. Other circle members skip the file.
func (m chatMembership) authorizeVisitorRoom(ev *SharedEvent) (bool, error) {
	if ev == nil || !validVisitorRoomEvent(*ev) || !strings.EqualFold(ev.To, m.self.ID) {
		return false, nil
	}
	circle, address, err := m.route(ev.From)
	if err != nil {
		return false, err
	}
	wantID := visitorRoomPrefix + chatHash(ev.VisitorApp, circle.Circle, ev.From, ev.To)
	if circle.Circle != ev.ChatCircle || address != ev.storage || ev.RoomID != wantID {
		return false, fmt.Errorf("visitor room: stored envelope does not match the local circle membership")
	}
	return true, nil
}

func ensureVisitorRoom(id, address, serving, admin string) (*State, error) {
	st, err := loadState(id)
	if err == nil {
		if st.Status != "open" || !st.Board || !st.Shared || st.ContactChat != nil || st.Storage != address ||
			len(st.Participants) != 0 || st.Human != serving || len(st.Observers) != 1 || st.Observers[0] != admin {
			return nil, fmt.Errorf("visitor room: %s conflicts with the dedicated visitor-question room", id)
		}
		return st, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	cwd, _ := os.Getwd()
	st = &State{
		ID: id, Room: assignRoom(), Topic: "Visitor questions", Board: true, Shared: true,
		Storage: address, Human: serving, Initiator: serving, Observers: []string{admin},
		Status: "open", Cwd: cwd, Out: OutStore, TurnTimeout: "20m", Created: nowFn(),
	}
	if err := st.Validate(); err != nil {
		return nil, err
	}
	dir, err := storeDir(id)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return nil, err
	}
	if err := st.save(); err != nil {
		return nil, err
	}
	return st, nil
}
