package meet

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chatbuffer"
)

// heldBufferError marks a post held pending: not filed, not acknowledged,
// and the buffer cursor is not advanced past it.
type heldBufferError struct{ msg string }

func (e *heldBufferError) Error() string { return e.msg }

// IsBufferHeld reports whether err is a held-post error.
func IsBufferHeld(err error) bool {
	var he *heldBufferError
	return errors.As(err, &he)
}

func bufferHeldError(p chatbuffer.Post) error {
	return &heldBufferError{msg: fmt.Sprintf("meet-buffer-intake: [buffer-post-held] post %s in room %s held: the room is not known here or sender %q is not on its roster; fix: inspect the room with bashy meet show %s, then retry with bashy inbox", p.ID, p.Room, p.From, p.Room)}
}

// knownRoomSender reports whether from is on the known room's roster.
func knownRoomSender(st *State, host, from string) bool {
	if st == nil {
		return false
	}
	candidates := sharedRoster(st, host)
	for _, a := range st.attendees() {
		candidates = append(candidates, a, QualifySharedSeat(a, host))
	}
	return containsFold(candidates, from)
}

// bufferAbsence remembers, for a short while, that a hub does not offer
// the delivery buffer, so each send does not probe again.
const bufferAbsenceTTL = 5 * time.Minute

var (
	bufferAbsenceMu sync.Mutex
	bufferAbsence   = map[string]time.Time{}
)

func bufferIsAbsent(base string) bool {
	if base == "" {
		return false
	}
	bufferAbsenceMu.Lock()
	defer bufferAbsenceMu.Unlock()
	until, ok := bufferAbsence[base]
	if !ok {
		return false
	}
	if time.Now().After(until) {
		delete(bufferAbsence, base)
		return false
	}
	return true
}

func rememberBufferAbsent(base string) {
	if base == "" {
		return
	}
	bufferAbsenceMu.Lock()
	defer bufferAbsenceMu.Unlock()
	bufferAbsence[base] = time.Now().Add(bufferAbsenceTTL)
}

func forgetBufferAbsent(base string) {
	bufferAbsenceMu.Lock()
	defer bufferAbsenceMu.Unlock()
	delete(bufferAbsence, base)
}

// bufferClientFn supplies the hub delivery-buffer client. Tests replace it.
// A nil client means no hub credential is configured: sends keep the direct
// store path (the Git history path is unchanged either way).
var bufferClientFn = func(ctx context.Context) (*chatbuffer.Client, error) {
	return chatbuffer.FromAccount()
}

func bufferCircleOf(msg SharedEvent) string {
	if msg.Circle != "" {
		return msg.Circle
	}
	if msg.ChatCircle != "" {
		if _, circle, ok := strings.Cut(msg.ChatCircle, "/"); ok && circle != "" {
			return circle
		}
		return msg.ChatCircle
	}
	if msg.ownsStorage {
		return "owner"
	}
	return ""
}

func bufferRecipients(msg SharedEvent) []string {
	if strings.TrimSpace(msg.To) != "" {
		return []string{msg.To}
	}
	var out []string
	for _, seat := range msg.Roster {
		if seat != "" && !strings.EqualFold(seat, msg.From) {
			out = append(out, seat)
		}
	}
	return out
}

// postToBuffer posts one shared post to the hub buffer. It reports whether
// the buffer was attempted at all (a configured client and a known circle).
func postToBuffer(ctx context.Context, msg SharedEvent) (bool, error) {
	circle := bufferCircleOf(msg)
	if circle == "" {
		return false, nil
	}
	client, err := bufferClientFn(ctx)
	if err != nil {
		return true, fmt.Errorf("chat-buffer: could not build the hub client (%w); fix: check the hub with bashy profile show --json, then retry with bashy inbox", err)
	}
	if client == nil {
		return false, nil
	}
	if bufferIsAbsent(client.BaseURL) {
		return false, nil
	}
	envelope, err := json.Marshal(msg)
	if err != nil {
		return true, fmt.Errorf("chat-buffer: could not encode the envelope for post %s in room %s (%w); fix: inspect the room with bashy meet show %s, then retry with bashy inbox", msg.ID, msg.RoomID, err, msg.RoomID)
	}
	post := chatbuffer.Post{
		Room: msg.RoomID, ID: msg.ID, From: msg.From, To: bufferRecipients(msg), Body: msg.Body, Envelope: envelope,
	}
	if encoded, merr := json.Marshal(post); merr != nil {
		return true, fmt.Errorf("chat-buffer: could not encode post %s in room %s (%w); fix: inspect the room with bashy meet show %s, then retry with bashy inbox", msg.ID, msg.RoomID, merr, msg.RoomID)
	} else if len(encoded) > chatbuffer.MaxRequestBytes {
		return true, fmt.Errorf("chat-buffer: [too-large] post %s in room %s is %d bytes, over the 8 KiB whole-request limit; fix: shorten the post with bashy meet show %s, then retry with bashy inbox", msg.ID, msg.RoomID, len(encoded), msg.RoomID)
	}
	_, err = client.Post(ctx, circle, post)
	if err != nil {
		if chatbuffer.IsNoBuffer(err) {
			rememberBufferAbsent(client.BaseURL)
			return false, nil
		}
		return true, err
	}
	forgetBufferAbsent(client.BaseURL)
	return true, nil
}

func bufferCursorPath(circle, seat string) (string, error) {
	base, err := baseDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(circle + "\x00" + seat))
	return filepath.Join(base, "buffer-cursors", fmt.Sprintf("%x", sum[:8])), nil
}

func loadBufferCursor(circle, seat string) (string, error) {
	p, err := bufferCursorPath(circle, seat)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("meet-buffer-cursor: could not read the buffer cursor (%w); fix: retry intake with bashy inbox", err)
	}
	return strings.TrimSpace(string(b)), nil
}

func saveBufferCursor(circle, seat, cursor string) error {
	p, err := bufferCursorPath(circle, seat)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("meet-buffer-cursor: could not create the buffer cursor directory (%w); fix: retry intake with bashy inbox", err)
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(cursor+"\n"), 0o600); err != nil {
		return fmt.Errorf("meet-buffer-cursor: could not write the buffer cursor (%w); fix: retry intake with bashy inbox", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("meet-buffer-cursor: could not save the buffer cursor (%w); fix: retry intake with bashy inbox", err)
	}
	return nil
}

// DeliverFromBuffer waits once on the hub buffer for seat in circle (long
// poll with the persisted cursor, never a timer), files each post into its
// room transcript once (dedupe by post id in DeliverShared), acks it, and
// persists the returned cursor so a restart resumes where this pass ended.
func DeliverFromBuffer(ctx context.Context, circle, seat string) (int, error) {
	client, err := bufferClientFn(ctx)
	if err != nil {
		return 0, fmt.Errorf("chat-buffer: could not build the hub client (%w); fix: check the hub with bashy profile show --json, then retry with bashy inbox", err)
	}
	if client == nil {
		return 0, nil
	}
	if bufferIsAbsent(client.BaseURL) {
		return 0, nil
	}
	cursor, err := loadBufferCursor(circle, seat)
	if err != nil {
		return 0, err
	}
	res, err := client.Wait(ctx, circle, seat, cursor, 25)
	if err != nil {
		if chatbuffer.IsNoBuffer(err) {
			rememberBufferAbsent(client.BaseURL)
			return 0, nil
		}
		return 0, err
	}
	forgetBufferAbsent(client.BaseURL)
	host := storageHost()
	delivered := 0
	for _, p := range res.Posts {
		var ev SharedEvent
		if len(p.Envelope) > 0 {
			if err := json.Unmarshal(p.Envelope, &ev); err != nil {
				return delivered, fmt.Errorf("meet-buffer-intake: post %s in room %s has an unreadable envelope (%w); fix: inspect the room with bashy meet show %s, then retry with bashy inbox", p.ID, p.Room, err, p.Room)
			}
			if ev.ID == "" {
				ev.ID = p.ID
			}
			if ev.RoomID == "" {
				ev.RoomID = p.Room
			}
			if ev.From == "" {
				ev.From = p.From
			}
			if ev.Body == "" {
				ev.Body = p.Body
			}
			if ev.At.IsZero() {
				ev.At = p.At
			}
			if ev.Kind == "" {
				ev.Kind = "message"
			}
			if ev.Circle == "" && ev.ChatCircle == "" {
				ev.Circle = circle
			}
			if ev.To == "" && len(p.To) == 1 {
				ev.To = p.To[0]
			}
		} else {
			st, serr := loadState(p.Room)
			if serr != nil || st == nil || !knownRoomSender(st, host, p.From) {
				return delivered, bufferHeldError(p)
			}
			ev = SharedEvent{
				ID: p.ID, RoomID: p.Room, Circle: circle,
				Roster: sharedRoster(st, host),
				From:   p.From, Body: p.Body, At: p.At, Kind: "message",
			}
			if len(p.To) == 1 {
				ev.To = p.To[0]
			}
		}
		ev.buffered = true
		if st, serr := loadState(p.Room); serr == nil && st != nil && st.ContactChat != nil {
			ev.contact = st.ContactChat
			ev.ChatCircle = st.ContactChat.Circle
			ev.storage = st.Storage
			ev.Roster = st.ContactChat.roster()
			// Contact roster seats are profile ids; the wire From/To stay
			// as the hub delivered them for dedupe and display.
		}
		filed, err := DeliverShared(ev, host)
		if err != nil {
			return delivered, fmt.Errorf("meet-buffer-intake: post %s in room %s could not be filed (%w); fix: retry intake with bashy inbox", p.ID, p.Room, err)
		}
		if filed {
			delivered++
		}
		if err := client.Ack(ctx, circle, p.ID, seat); err != nil {
			return delivered, fmt.Errorf("meet-buffer-intake: post %s was filed but not acknowledged (%w); fix: retry intake with bashy inbox", p.ID, err)
		}
	}
	if res.Cursor != "" && res.Cursor != cursor {
		if err := saveBufferCursor(circle, seat, res.Cursor); err != nil {
			return delivered, err
		}
	}
	return delivered, nil
}

// deliverBufferForLocalSeats runs one buffer wait per (circle, local seat)
// pair found on the local shared rooms.
func deliverBufferForLocalSeats(ctx context.Context, rooms []*State) (int, []error) {
	host := storageHost()
	type pair struct{ circle, seat string }
	seen := map[pair]bool{}
	var pairs []pair
	for _, st := range rooms {
		if st == nil || !st.Shared {
			continue
		}
		circle := st.Circle
		if circle == "" && st.ContactChat != nil {
			_, c, _ := strings.Cut(st.ContactChat.Circle, "/")
			circle = c
		}
		if circle == "" {
			circle = st.OwnedStorageCircle
		}
		if circle == "" {
			continue
		}
		for _, seat := range sharedRoster(st, host) {
			local := seat
			if _, h, ok := bus.SplitSeatAddress(seat); ok {
				if !strings.EqualFold(h, host) {
					continue
				}
			} else {
				local = QualifySharedSeat(seat, host)
			}
			p := pair{circle, local}
			if !seen[p] {
				seen[p] = true
				pairs = append(pairs, p)
			}
		}
	}
	delivered := 0
	var failures []error
	for _, p := range pairs {
		n, err := DeliverFromBuffer(ctx, p.circle, p.seat)
		delivered += n
		if err != nil {
			failures = append(failures, err)
		}
	}
	return delivered, failures
}
