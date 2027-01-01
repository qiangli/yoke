package meet

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/social"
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

// bufferReadTTL is how long a successful buffer read on this host counts as
// evidence that new posts reach it through the hub buffer. The one-minute
// job reads the buffer on every pass, so a working buffer keeps it fresh.
const bufferReadTTL = 2 * time.Minute

// bufferReadFile is the on-disk stamp of this host's last intake whose
// buffer reads all succeeded, under the meet store root: each CLI call is a
// new process. Empty when there is no root.
func bufferReadFile(base string) string {
	if base == "" {
		return ""
	}
	root, err := baseDir()
	if err != nil || root == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(base))
	return filepath.Join(root, ".buffer-read", fmt.Sprintf("%x", sum[:8]))
}

// bufferReadRecently reports whether this host read the hub buffer at base
// without a failure within bufferReadTTL.
func bufferReadRecently(base string) bool {
	path := bufferReadFile(base)
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && time.Since(fi.ModTime()) < bufferReadTTL
}

// bufferReadRefresh is how old the stamp must be before a read rewrites it.
// The stamp lives under the meet store, which inbox pollers watch for change:
// rewriting it on every read woke the next full inbox read, so an idle
// steward re-read its inbox back to back (S885.1).
const bufferReadRefresh = bufferReadTTL / 4

func markBufferRead(base string) {
	path := bufferReadFile(base)
	if path == "" {
		return
	}
	if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) < bufferReadRefresh {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0o700) == nil && os.WriteFile(path, nil, 0o600) == nil {
		now := time.Now()
		_ = os.Chtimes(path, now, now)
	}
}

// markBufferUnread drops the stamp: a buffer read failed, or the hub offers
// no buffer, so posts may live only in the stores.
func markBufferUnread(base string) {
	if path := bufferReadFile(base); path != "" {
		_ = os.Remove(path)
	}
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
		// A contact chat names the circle owner explicitly: a bare circle
		// name would resolve to the member's own circle of that name.
		return msg.ChatCircle
	}
	if msg.ownsStorage {
		return "owner"
	}
	return ""
}

// contactHumanSeat is a person's seat on the hub buffer. A contact chat is
// addressed to the person; the hub lets their own outposts read it.
func contactHumanSeat(profileID string) string { return "human@" + profileID }

// bufferSender is the seat a post is sent from. A contact chat's envelope
// names the sender by profile id; on the wire a paired outpost sends from
// its own agent seat and any other credential from the person's seat.
func bufferSender(msg SharedEvent) string {
	if msg.ChatCircle == "" {
		return msg.From
	}
	if msg.FromSeat != "" {
		return msg.FromSeat
	}
	return contactHumanSeat(msg.From)
}

func bufferRecipients(msg SharedEvent) []string {
	seen := map[string]bool{}
	var out []string
	add := func(seat string) {
		key := strings.ToLower(strings.TrimSpace(seat))
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, strings.TrimSpace(seat))
	}
	if msg.ChatCircle != "" {
		for _, id := range msg.Roster {
			if id != "" && id != msg.From {
				add(contactHumanSeat(id))
			}
		}
		return out
	}
	if !toWholeRoom(msg.To) {
		add(msg.To)
		return out
	}
	for _, seat := range msg.Roster {
		if seat != "" && !strings.EqualFold(seat, msg.From) {
			add(seat)
		}
	}
	return out
}

// toWholeRoom reports an addressee that means the room: none, or "all".
func toWholeRoom(to string) bool {
	return strings.TrimSpace(to) == "" || isAllSeats(to)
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
	msg.ToAll = msg.ChatCircle == "" && toWholeRoom(msg.To)
	envelope, err := json.Marshal(msg)
	if err != nil {
		return true, fmt.Errorf("chat-buffer: could not encode the envelope for post %s in room %s (%w); fix: inspect the room with bashy meet show %s, then retry with bashy inbox", msg.ID, msg.RoomID, err, msg.RoomID)
	}
	post := chatbuffer.Post{
		Room: msg.RoomID, ID: msg.ID, From: bufferSender(msg), To: bufferRecipients(msg), Body: msg.Body, Envelope: envelope,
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

// singleBufferAddressee returns who a post with no mark for the whole room is
// addressed to: its only recipient. A browser page from before the mark sent
// a direct message as the addressee plus itself, and a message to the room as
// the seats it had seen plus itself, so [X, sender] means X only in a room of
// two seats. Anything else is to the room ("").
func singleBufferAddressee(from string, to, roster []string) string {
	if len(to) == 1 {
		return to[0]
	}
	var others []string
	for _, seat := range to {
		if seat != "" && !strings.EqualFold(seat, from) {
			others = append(others, seat)
		}
	}
	if len(others) != 1 {
		return ""
	}
	seats := map[string]bool{strings.ToLower(from): true}
	for _, seat := range roster {
		if seat != "" {
			seats[strings.ToLower(seat)] = true
		}
	}
	if len(seats) > 2 {
		return ""
	}
	return others[0]
}

// DeliverFromBuffer waits once on the hub buffer for seat in circle (long
// poll with the persisted cursor, never a timer), files each post into its
// room transcript once (dedupe by post id in DeliverShared), acks it, and
// persists the returned cursor so a restart resumes where this pass ended.
func DeliverFromBuffer(ctx context.Context, circle, seat string) (int, error) {
	return deliverFromBuffer(ctx, circle, seat, true, nil)
}

// deliverFromBuffer is one buffer pass. wait selects a long poll; a contact
// pass reads without waiting, because it covers every contact circle. A
// contact post is admitted through the contact chat membership check.
func deliverFromBuffer(ctx context.Context, circle, seat string, wait bool, membership func() (chatMembership, error)) (int, error) {
	client, err := bufferClientFn(ctx)
	if err != nil {
		return 0, fmt.Errorf("chat-buffer: could not build the hub client (%w); fix: check the hub with bashy profile show --json, then retry with bashy inbox", err)
	}
	if client == nil {
		return 0, nil
	}
	if bufferIsAbsent(client.BaseURL) {
		markBufferUnread(client.BaseURL)
		return 0, nil
	}
	cursor, err := loadBufferCursor(circle, seat)
	if err != nil {
		markBufferUnread(client.BaseURL)
		return 0, err
	}
	var res chatbuffer.Result
	if wait {
		res, err = client.Wait(ctx, circle, seat, cursor, 25)
	} else {
		res, err = client.Read(ctx, circle, seat, cursor)
	}
	if err != nil {
		markBufferUnread(client.BaseURL)
		if chatbuffer.IsNoBuffer(err) {
			rememberBufferAbsent(client.BaseURL)
			return 0, nil
		}
		return 0, err
	}
	forgetBufferAbsent(client.BaseURL)
	markBufferRead(client.BaseURL)
	host := storageHost()
	delivered := 0
	for _, p := range res.Posts {
		if p.Room == chatbuffer.PoolRoom {
			continue
		}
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
			if ev.To == "" && !ev.ToAll && !p.ToAll {
				roster := ev.Roster
				if st, serr := loadState(p.Room); len(roster) == 0 && serr == nil && st != nil {
					roster = sharedRoster(st, host)
				}
				ev.To = singleBufferAddressee(p.From, p.To, roster)
			}
		} else {
			st, serr := loadState(p.Room)
			if serr != nil || st == nil || (!knownRoomSender(st, host, p.From) && openGroup(st) == "") {
				return delivered, bufferHeldError(p)
			}
			ev = SharedEvent{
				ID: p.ID, RoomID: p.Room, Circle: circle,
				Roster: sharedRoster(st, host),
				From:   p.From, Body: p.Body, At: p.At, Kind: "message",
			}
			if !p.ToAll {
				ev.To = singleBufferAddressee(p.From, p.To, ev.Roster)
			}
		}
		ev.buffered = true
		if ev.Account != "" && ev.From != p.From {
			return delivered, bufferHeldError(p)
		}
		if ev.ChatCircle != "" || strings.HasPrefix(ev.RoomID, contactChatPrefix) {
			if membership == nil {
				membership = func() (chatMembership, error) { return loadChatMembership(ctx) }
			}
			m, err := membership()
			if err != nil {
				return delivered, err
			}
			// The hub bound the sending seat to the posting credential;
			// the envelope's seat claim is not trusted over it.
			ev.FromSeat = p.From
			// A contact post addresses the room; the wire recipient is
			// only the person's buffer seat.
			ev.To = ""
			local, err := m.authorizeContactChat(&ev, host)
			if err != nil {
				return delivered, fmt.Errorf("meet-buffer-intake: post %s in room %s: %w", p.ID, p.Room, err)
			}
			if !local {
				return delivered, bufferHeldError(p)
			}
		}
		filed, err := DeliverShared(ev, host)
		var held *groupPostHeld
		if errors.As(err, &held) {
			return delivered, &heldBufferError{msg: "meet-buffer-intake: [group-post-held] " + held.Error()}
		}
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

// deliverBufferForLocalSeats reads the buffer once, without waiting, for
// each (circle, local seat) pair found on the local shared rooms. The intake
// pass is one-shot (inbox, chat read and the one-minute job all run it): a
// long poll here held every seat with nothing new for up to 25 s, one seat
// after another, past inbox's 20 s limit. Callers that want to wait for a
// reply use DeliverFromBuffer.
// contactProfile is the paired profile the intake pass already read, so the
// contact pass neither reads it again nor reports an outage twice.
type contactProfile struct {
	profile  social.Profile
	err      error
	reported bool // the outage is already in the intake's held list
}

func deliverBufferForLocalSeats(ctx context.Context, rooms []*State, self contactProfile) (int, []error) {
	host := storageHost()
	type pair struct{ circle, seat string }
	seen := map[pair]bool{}
	var pairs []pair
	for _, st := range rooms {
		if st == nil || !st.Shared {
			continue
		}
		if st.ContactChat != nil {
			continue // contact chats are read on the person's seat below
		}
		circle := st.Circle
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
		n, err := deliverFromBuffer(ctx, p.circle, p.seat, false, nil)
		delivered += n
		if err != nil {
			failures = append(failures, err)
		}
	}
	n, errs := deliverContactBuffer(ctx, rooms, self)
	failures = append(failures, errs...)
	if len(failures) > 0 {
		// A seat the pass could not read may have posts only in the stores.
		if client, err := bufferClientFn(ctx); err == nil && client != nil {
			markBufferUnread(client.BaseURL)
		}
	}
	return delivered + n, failures
}

// deliverContactBuffer reads the person's seat in every circle shared with a
// contact: the circles this account owns that hold a contact, and each
// circle a contact owns that this account belongs to (named by the store
// link on the owner's card), plus every open contact room's circle. A
// first message opens its room here, so no room has to exist beforehand.
func deliverContactBuffer(ctx context.Context, rooms []*State, self contactProfile) (int, []error) {
	cached, err := book.Load("", "")
	if err != nil || len(cached.Members) == 0 {
		return 0, nil
	}
	if self.err != nil {
		// Like the store pass, a profile outage holds contact intake
		// pending; the next pass retries.
		if self.reported {
			return 0, nil
		}
		return 0, []error{&heldBufferError{msg: fmt.Sprintf("meet-buffer-intake: [buffer-post-held] contact chats held pending: %v", self.err)}}
	}
	m, err := chatMembershipForProfile(self.profile)
	if err != nil {
		return 0, []error{err}
	}
	seen := map[string]bool{}
	var circles []string
	add := func(circle string) {
		if circle != "" && !seen[circle] {
			seen[circle] = true
			circles = append(circles, circle)
		}
	}
	peers := make([]string, 0, len(m.book.Members))
	for peer := range m.book.Members {
		peers = append(peers, peer)
	}
	slices.Sort(peers)
	for _, peer := range peers {
		if circle := m.book.Circles[peer]; circle != "" && circle != social.OutpostStorageCircle {
			add(m.self.ID + "/" + circle)
		}
		if m.book.CircleOwners[peer] {
			if circle, _, err := social.CircleStorageLink(m.book.Cards[peer].Card); err == nil && circle != "" {
				add(peer + "/" + circle)
			}
		}
	}
	for _, st := range rooms {
		if st != nil && st.ContactChat != nil && st.Status == "open" {
			add(st.ContactChat.Circle)
		}
	}
	seat := contactHumanSeat(m.self.ID)
	membership := func() (chatMembership, error) { return m, nil }
	delivered := 0
	var failures []error
	for _, circle := range circles {
		n, err := deliverFromBuffer(ctx, circle, seat, false, membership)
		delivered += n
		if err != nil {
			failures = append(failures, err)
		}
	}
	return delivered, failures
}
