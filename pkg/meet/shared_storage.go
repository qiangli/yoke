package meet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/qiangli/yoke/pkg/feed"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/social"
)

// SharedStorageAddresses supplies configured circle addresses before this host
// has a mirror room. Tests can supply an isolated store list.
var SharedStorageAddresses = contacts.IncomingCircleStorageAddresses

// visitStoreFiles visits one circle store's new files. Tests replace it to
// time the pass without a network.
var visitStoreFiles = feed.VisitStoreFilesWithin

var readStoreFile = feed.ReadStoreFile

const maxStoreAudience = 32 * 1024

// storeAudience returns who the hub says may read a post it wrote into a
// store. The hub writes a post to several named seats, or to the whole room,
// as a room message, and keeps the exact readers beside it. A nil list and no
// error means there is none.
func storeAudience(ctx context.Context, store, room, id string) ([]string, error) {
	file := room + "/.recipients/" + id + ".json"
	data, err := readStoreFile(ctx, store, "rooms", file, maxStoreAudience)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("meet-storage-audience: could not read who may read post %s in room %s: %w; retry with bashy inbox", id, room, err)
	}
	seats := []string{}
	if err := json.Unmarshal(data, &seats); err != nil {
		return nil, fmt.Errorf("meet-storage-audience: invalid readers of post %s in room %s: %w; inspect rooms/%s in the store", id, room, err, file)
	}
	return seats, nil
}

// readsHere reports whether one of readers is a seat at one of hosts: this
// machine's names, and the account's profile id for its person and other
// account seats.
func readsHere(readers, hosts []string) bool {
	for _, seat := range readers {
		if _, host, ok := bus.SplitSeatAddress(seat); ok && slices.ContainsFunc(hosts, func(mine string) bool {
			return mine != "" && strings.EqualFold(host, mine)
		}) {
			return true
		}
	}
	return false
}

// hasQualifiedSeat reports whether any seat in readers carries a host part
// that could match an account profile id once the profile can be read again.
func hasQualifiedSeat(readers []string) bool {
	return slices.ContainsFunc(readers, func(seat string) bool {
		_, _, ok := bus.SplitSeatAddress(seat)
		return ok
	})
}

// StoreFetchWindow is how long a store refreshed from its remote is read
// from this host's copy instead of being fetched again. New posts arrive
// through the hub buffer; a store fetch only catches posts that never
// reached it (the hub was down at send time, the sender had no hub
// credential, or the buffer copy expired). The owner's pickup cadence is one
// minute and the one-minute job runs this same pass, so the window stays a
// little under a minute: the job still fetches every store each minute, and
// an agent's inbox or chat read in between skips the network round trip.
// Unvisited posts, held or failed ones included, are still read from the
// local copy and reported on every pass. Tests that write a store and read
// it back at once set it to zero.
var StoreFetchWindow = 50 * time.Second

// storeFetchWindow is the window for this host's pass. It applies only when
// new posts are known to reach this host through the hub buffer: a recent
// intake read the buffer with no failure. With no hub credential, a hub
// that offers no buffer, or a failed buffer read, posts may live only in
// the stores, so each read fetches (window 0) and a post just sent is seen
// by the next read.
func storeFetchWindow(ctx context.Context) time.Duration {
	if StoreFetchWindow <= 0 {
		return 0
	}
	client, err := bufferClientFn(ctx)
	if err != nil || client == nil || bufferIsAbsent(client.BaseURL) || !bufferReadRecently(client.BaseURL) {
		return 0
	}
	return StoreFetchWindow
}

// visitSharedStore runs one store's fetch outside fileMu and files each of
// its posts inside it, so posts file one at a time across passes.
func visitSharedStore(ctx context.Context, store string, window time.Duration, fileMu *sync.Mutex, file func(path string, data []byte) error) error {
	return visitStoreFiles(ctx, store, "rooms", maxStoreEnvelope, window, func(path string, data []byte) error {
		fileMu.Lock()
		defer fileMu.Unlock()
		return file(path, data)
	})
}

func (sf *sessionFlags) checkSharedOptions() error {
	if sf.shared && !sf.board || sf.circle != "" && !sf.shared {
		return fmt.Errorf("meet: [shared-board-required] use bashy meet open --shared --board --topic TOPIC for shared rooms")
	}
	return nil
}

func (sf *sessionFlags) configureShared(ctx context.Context, st *State) error {
	if sf.circle != "" {
		address, err := contacts.CircleStorage(ctx, sf.circle)
		if err != nil {
			return err
		}
		st.Shared, st.Storage = true, address
		st.Circle = sf.circle
		if _, name, ok := strings.Cut(sf.circle, "/"); ok {
			st.Circle = name
		}
		if !strings.Contains(sf.circle, "/") {
			st.OwnedStorageCircle = sf.circle
		}
		return nil
	}
	if !sf.shared {
		return nil
	}
	if SharedSessionID == nil {
		return fmt.Errorf("meet: --shared needs the relay bashy wires (not available here)")
	}
	sid, err := SharedSessionID()
	if err != nil {
		return fmt.Errorf("meet: --shared: %w", err)
	}
	st.Shared, st.Session = true, sid
	return nil
}

var storeIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Leave room for transcript metadata even when every envelope string becomes
// part of the resulting event.
const maxStoreEnvelope = maxTranscriptLine / 2

func validStoreID(id string) bool {
	return storeIDPattern.MatchString(id) && !strings.HasSuffix(id, ".") && filepath.IsLocal(id)
}

func storageHost() string {
	if host, _, _ := fleet.PairedOutpost(); host != "" {
		return host
	}
	env := principal.DefaultEnv()
	if env.Paired && env.PairedName != "" {
		return env.PairedName
	}
	if env.Hostname != "" {
		return env.Hostname
	}
	return "localhost"
}

func relaySharedStorage(ctx context.Context, st *State, ev Event) error {
	id := ""
	if ev.Origin != nil {
		id, _ = strings.CutPrefix(ev.Origin.Source, sharedOriginPrefix)
	}
	if !validStoreID(id) || !validStoreID(st.ID) {
		return fmt.Errorf("meet-storage-id: post saved locally; inspect its room and origin with bashy meet show -- %s", quoteStorageArg(st.ID))
	}
	ownerStore := st.OwnedStorageCircle == social.OutpostStorageCircle || strings.HasPrefix(st.ID, outpostChatPrefix)
	host := storageHost()
	if ownerStore {
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		pairedHost, address, err := social.OwnerCircleStorage(readCtx)
		cancel()
		if err != nil {
			return fmt.Errorf("meet: post %s saved locally in %s: %w", id, st.ID, err)
		}
		if address != st.Storage {
			return fmt.Errorf("meet: post %s saved locally in %s: the room uses a superseded owner store; run %s and open an owner room with bashy meet open --board --shared --circle owner --topic TOPIC",
				id, st.ID, social.VerifyOwnerStorage)
		}
		host = pairedHost
	}
	to := ev.To
	if !isAllSeats(to) {
		to = QualifySharedSeat(to, host)
	}
	msg := SharedEvent{
		ID: id, RoomID: st.ID, Topic: st.Topic, Roster: sharedRoster(st, host),
		From: QualifySharedSeat(ev.Speaker, host), To: to,
		Kind: ev.Kind, At: ev.TS, ownsStorage: ownerStore,
	}
	msg.Circle = st.Circle
	if msg.Circle == "" {
		msg.Circle = st.OwnedStorageCircle
	}
	if group := openGroup(st); group != "" {
		if organizer := organizerSeat(st, host); organizer != "" && strings.EqualFold(msg.From, organizer) {
			msg.Organizer, msg.OpenGroup = organizer, group
		}
		if msg.OpenGroup != "" || !knownRoomSender(st, host, msg.From) {
			profileCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			profile, err := social.CircleStorageProfile(profileCtx)
			cancel()
			if err != nil || profile.ID == "" {
				return fmt.Errorf("meet: post %s saved locally in %s: could not identify the posting account; check bashy profile show --json", id, st.ID)
			}
			msg.Account = profile.ID
		}
	}
	from, addressee := msg.From, msg.To
	if isAllSeats(addressee) {
		addressee = ""
	}
	if c := st.ContactChat; c != nil {
		addressee = c.Peer
		if ev.FromSeat != "" {
			from = ev.FromSeat
		}
		msg.ChatCircle, msg.Roster, msg.From, msg.To = c.Circle, c.roster(), c.Self, ""
		msg.FromSeat = ev.FromSeat
	}
	msg.Body = bus.RedactCrossHostSend(ev.Text, "room", from, addressee)
	if err := putSharedStorage(ctx, st.Storage, msg); err != nil {
		return fmt.Errorf("meet: post %s saved locally in %s: %w", id, st.ID, err)
	}
	return nil
}

func putSharedStorage(ctx context.Context, store string, msg SharedEvent) error {
	// Circle rooms post through the hub delivery buffer first. Only a
	// hub-unreachable failure may fall back, and only for the owner's own
	// outposts (direct store write); a member's outpost fails loudly.
	if attempted, err := postToBuffer(ctx, msg); attempted {
		if err == nil {
			return nil
		}
		if !chatbuffer.IsUnreachable(err) {
			return fmt.Errorf("meet: post %s saved locally in %s: %w", msg.ID, msg.RoomID, err)
		}
		if !msg.ownsStorage {
			return fmt.Errorf("meet: post %s saved locally in %s: %w", msg.ID, msg.RoomID, err)
		}
		// Owner fallback: fall through to the direct store write below.
	}
	return putDirectStore(ctx, store, msg)
}

func putDirectStore(ctx context.Context, store string, msg SharedEvent) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("meet-storage-envelope: could not encode post %s: %w; inspect the room with bashy meet show %s", msg.ID, err, msg.RoomID)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := feed.PutStoreFile(ctx, store, storeMessagePath(msg.RoomID, msg.ID), data); err != nil {
		return fmt.Errorf("meet: [%s] could not publish post %s in %s: %w; use %s --write",
			social.StorageUnreachable, msg.ID, msg.RoomID, err, sharedStoreVerify(store, msg.ownsStorage))
	}
	return nil
}

// isMinimalStoreEnvelope reports whether a store envelope lacks the full
// SharedEvent fields: the hub's minimal envelope for hub-originated posts
// carries only id, room_id, from, to, kind, body and at, with no topic and
// no roster keys. A full envelope marshalled by a peer always carries the
// topic and roster keys (even when empty), so it keeps the existing intake
// and admission rules.
func isMinimalStoreEnvelope(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return false
	}
	_, hasTopic := fields["topic"]
	_, hasRoster := fields["roster"]
	return !hasTopic && !hasRoster
}

func storeMessagePath(room, id string) string {
	return "rooms/" + room + "/msg/" + id + ".json"
}

// SharedStorageIntake is the result of one shared-storage intake pass: the
// posts filed from every configured store, plus posts and stores left pending.
type SharedStorageIntake struct {
	Delivered int
	// Held names posts and stores awaiting admission or transport repair.
	Held []string
	// Stale is the structured form of the StoreNotSynced line in Held.
	Stale *feed.StoreNotice
}

// StoreNotSynced starts the Held line for a store read from its saved copy.
const StoreNotSynced = "meet-storage-intake: [store-not-synced]"

// splitNotSynced separates the not-synced report from a store's other failures.
func splitNotSynced(err error) (stale *feed.NotSyncedError, rest error) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var others []error
		for _, e := range joined.Unwrap() {
			if ns, other := splitNotSynced(e); ns != nil {
				stale = ns
			} else if other != nil {
				others = append(others, other)
			}
		}
		return stale, errors.Join(others...)
	}
	if errors.As(err, &stale) {
		return stale, nil
	}
	return nil, err
}

// DeliverSharedStorage pulls every configured store and files all eligible
// posts. A refused file leaves its cursor pending while other files and
// stores continue to be delivered. When the own profile cannot be read the
// owner store stays fail-closed — it is neither polled nor written — and the
// hold is reported in the intake's Held entries instead of its error.
func DeliverSharedStorage(ctx context.Context) (SharedStorageIntake, error) {
	var intake SharedStorageIntake
	rooms, err := listSessions()
	if err != nil {
		return intake, fmt.Errorf("meet-storage-config: %w; check the room store with bashy meet list", err)
	}
	stores := map[string]struct{}{}
	ownerStores := map[string]bool{}
	for _, st := range rooms {
		if st.Shared && st.Storage != "" && st.ContactChat == nil {
			stores[st.Storage] = struct{}{}
			if st.OwnedStorageCircle == social.OutpostStorageCircle || strings.HasPrefix(st.ID, outpostChatPrefix) {
				ownerStores[st.Storage] = true
			}
		}
	}
	// Stores reached only through a contact's card belong to another owner.
	// A member may lack read access to one (the owner keeps history there);
	// the hub buffer still delivers, so a failed pull is held, not fatal.
	incomingOnly := map[string]bool{}
	if SharedStorageAddresses != nil {
		for _, store := range SharedStorageAddresses() {
			if store != "" {
				if _, own := stores[store]; !own {
					incomingOnly[store] = true
				}
				stores[store] = struct{}{}
			}
		}
	}
	var failures []error
	ownerHost, _, _ := fleet.PairedOutpost()
	profileCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	profile, profileErr := social.CircleStorageProfile(profileCtx)
	cancel()
	ownerAddress := ""
	heldBefore := len(intake.Held)
	if profileErr != nil {
		profileErr = fmt.Errorf("meet: [%s] could not read the paired profile: %w; check it with bashy profile show --json", social.StorageUnreachable, profileErr)
		for store := range ownerStores {
			intake.Held = append(intake.Held, fmt.Sprintf("meet-storage-intake: owner store %q held pending: %v", store, profileErr))
		}
		if len(ownerStores) == 0 && ownerHost != "" {
			intake.Held = append(intake.Held, fmt.Sprintf("meet-storage-intake: owner store discovery held pending: %v", profileErr))
		}
	} else {
		for circle := range profile.Cards {
			if circle == social.OutpostStorageCircle && ownerHost == "" {
				continue
			}
			if address, err := social.OwnCircleStorage(profile, circle); err == nil {
				stores[address] = struct{}{}
				if circle == social.OutpostStorageCircle {
					ownerAddress = address
					ownerStores[address] = true
				}
			}
		}
	}
	contactSelf := contactProfile{profile: profile, err: profileErr, reported: len(intake.Held) > heldBefore}
	if len(stores) == 0 {
		delivered, berrs := deliverBufferForLocalSeats(ctx, rooms, contactSelf)
		intake.Delivered += delivered
		for _, e := range berrs {
			if chatbuffer.IsUnreachable(e) || IsBufferHeld(e) {
				intake.Held = append(intake.Held, fmt.Sprintf("meet-buffer-intake: %v", e))
			} else {
				failures = append(failures, e)
			}
		}
		slices.Sort(intake.Held)
		return intake, errors.Join(failures...)
	}
	host := storageHost()
	loadMembership := sync.OnceValues(func() (chatMembership, error) { return chatMembershipForProfile(profile) })
	addresses := make([]string, 0, len(stores))
	for store := range stores {
		addresses = append(addresses, store)
	}
	slices.Sort(addresses)
	visits := addresses[:0]
	for _, store := range addresses {
		if ownerStores[store] && store != ownerAddress {
			// A mirror of the owner store whose card link rotated or
			// vanished stays pending until the owner repairs the link. The
			// hold is reported in the intake result, never as an error.
			if profileErr == nil {
				intake.Held = append(intake.Held, fmt.Sprintf("meet-storage-intake: owner store %q held pending: %v", store, social.NoCircleStorage(social.OutpostStorageCircle)))
			}
			continue
		}
		visits = append(visits, store)
	}
	// One store after another: a fetch can start a credential helper, and
	// stores fetched together opened a password window each. Failures are
	// reported in store order.
	var fileMu sync.Mutex
	window := storeFetchWindow(ctx)
	storeErrs := make([]error, len(visits))
	for i, store := range visits {
		func() {
			var profileHeld bool
			storeErrs[i] = visitSharedStore(ctx, store, window, &fileMu, func(path string, data []byte) error {
				parts := strings.Split(path, "/")
				if len(parts) < 3 || parts[2] != "msg" {
					return nil
				}
				var ev SharedEvent
				minimalEnvelope := false
				var listed []string // every seat of a minimal envelope's list
				if data != nil && json.Unmarshal(data, &ev) != nil {
					// The hub writes a minimal envelope whose `to` may be a list.
					var flex struct {
						ID     string          `json:"id"`
						RoomID string          `json:"room_id"`
						From   string          `json:"from"`
						To     json.RawMessage `json:"to"`
						Kind   string          `json:"kind"`
						Body   string          `json:"body"`
						At     time.Time       `json:"at"`
					}
					if json.Unmarshal(data, &flex) != nil {
						return fmt.Errorf("meet-storage-envelope: invalid post %q; use %s --file %s",
							path, sharedStoreVerify(store, ownerStores[store]), quoteStorageArg(path))
					}
					ev = SharedEvent{ID: flex.ID, RoomID: flex.RoomID, From: flex.From, Kind: flex.Kind, Body: flex.Body, At: flex.At}
					var to string
					if json.Unmarshal(flex.To, &to) == nil {
						ev.To = to
					} else {
						var tos []string
						if json.Unmarshal(flex.To, &tos) == nil && len(tos) > 0 {
							ev.To, listed = tos[0], tos
						}
					}
					minimalEnvelope = true
				}
				if ev.RoomID == chatbuffer.PoolRoom {
					return nil
				}
				if isMinimalStoreEnvelope(data) {
					minimalEnvelope = true
				}
				if data == nil ||
					!validStoreID(ev.RoomID) || !validStoreID(ev.ID) || path != storeMessagePath(ev.RoomID, ev.ID) ||
					strings.TrimSpace(ev.From) == "" || (ev.Kind != "" && ev.Kind != "message") ||
					strings.TrimSpace(ev.Body) == "" || bus.ValidateCoordinationBody(ev.Body) != nil {
					return fmt.Errorf("meet-storage-envelope: invalid post %q; use %s --file %s",
						path, sharedStoreVerify(store, ownerStores[store]), quoteStorageArg(path))
				}
				if profileErr != nil && strings.HasPrefix(ev.RoomID, outpostChatPrefix) {
					return profileErr
				}
				// A post for named readers is filed by them only. The
				// sender counts as one. One named seat (name@host) is its own
				// list; a post to several is a room message with its list
				// kept beside it. A machine with no account credential cannot
				// tell an account seat of its own, so it files one-seat posts.
				var readers []string
				if to := bus.NormalizeSeatAddress(ev.To); to != "" {
					if _, _, named := bus.SplitSeatAddress(to); named && (profile.ID != "" || profileErr != nil) {
						readers = append([]string{to}, listed...)
					}
				} else if minimalEnvelope {
					if readers, err = storeAudience(ctx, store, ev.RoomID, ev.ID); err != nil {
						return err
					}
				}
				if readers != nil {
					audience := append(slices.Clone(readers), ev.From)
					if !readsHere(audience, []string{host, ownerHost, profile.ID}) {
						if profileErr != nil && hasQualifiedSeat(audience) {
							if !profileHeld {
								profileHeld = true
								intake.Held = append(intake.Held, fmt.Sprintf("meet-storage-intake: store %q posts held pending: %v", store, profileErr))
							}
							return feed.ErrStoreFilePending
						}
						return nil
					}
				}
				ev.storage = store
				ev.Session = ""
				ev.ownsStorage = ownerAddress == store
				if ev.ownsStorage {
					ev.ownerProfileID = profile.ID
				}
				if strings.HasPrefix(ev.RoomID, visitorRoomPrefix) {
					if profileErr != nil {
						return profileErr
					}
					membership, err := loadMembership()
					if err != nil {
						return err
					}
					local, err := membership.authorizeVisitorRoom(&ev)
					if err != nil || !local {
						return err
					}
				} else if ev.ChatCircle != "" || strings.HasPrefix(ev.RoomID, contactChatPrefix) {
					if profileErr != nil {
						return profileErr
					}
					membership, err := loadMembership()
					if err != nil {
						return err
					}
					local, err := membership.authorizeContactChat(&ev, host)
					if err != nil || !local {
						return err
					}
				}
				if minimalEnvelope && ev.ChatCircle == "" && !strings.HasPrefix(ev.RoomID, visitorRoomPrefix) && !strings.HasPrefix(ev.RoomID, contactChatPrefix) {
					st, serr := loadState(ev.RoomID)
					if serr != nil || st == nil || (!knownRoomSender(st, host, ev.From) && openGroup(st) == "") {
						intake.Held = append(intake.Held, fmt.Sprintf("meet-storage-intake: [minimal-envelope-held] post %s in room %s held: the room is not known here or sender %q is not on its roster; fix: inspect the room with bashy meet show %s, then retry with bashy inbox", ev.ID, ev.RoomID, ev.From, ev.RoomID))
						return feed.ErrStoreFilePending
					}
					ev.Roster = sharedRoster(st, host)
					if st.Storage == "" {
						ev.storage = ""
					}
				}
				if profileErr == nil {
					ev.publishAdmission = func(admission SharedEvent) error {
						return putSharedStorage(ctx, store, admission)
					}
					ev.circleProfile = &profile
				}
				filed, err := DeliverShared(ev, host)
				var held *groupPostHeld
				if errors.As(err, &held) {
					intake.Held = append(intake.Held, fmt.Sprintf("meet-storage-intake: [group-post-held] %s: %v", path, held))
					return feed.ErrStoreFilePending
				}
				if err != nil {
					return fmt.Errorf("meet-storage-intake: %s: %w; retry intake with bashy inbox", path, err)
				}
				if filed {
					intake.Delivered++
				}
				return nil
			})
		}()
	}
	// A store of a circle this account only belongs to is history: the hub
	// still delivers, so it is reported apart from this account's own.
	var stale, history []*feed.NotSyncedError
	var historyStore string
	for i, store := range visits {
		ns, err := splitNotSynced(storeErrs[i])
		switch {
		case ns == nil:
		case incomingOnly[store]:
			if len(history) == 0 {
				historyStore = store
			}
			history = append(history, ns)
		default:
			stale = append(stale, ns)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("meet: intake from %q: %w; check the store with %s",
				store, err, sharedStoreVerify(store, ownerStores[store])))
		}
	}
	// One line for all stores that are not in sync.
	more := func(n int) string {
		if n < 2 {
			return ""
		}
		return fmt.Sprintf(" (and %d more)", n-1)
	}
	if len(stale) > 0 {
		intake.Held = append(intake.Held, fmt.Sprintf("%s %v%s", StoreNotSynced, stale[0], more(len(stale)+len(history))))
		intake.Stale = stale[0].Notice(len(stale) + len(history) - 1)
	} else if len(history) > 0 {
		intake.Held = append(intake.Held, fmt.Sprintf("meet-storage-intake: history store %q of a circle you belong to held pending (new messages still arrive through the hub): %v; ask the circle owner for read access%s",
			historyStore, history[0], more(len(history))))
	}
	// Buffer intake: one read per local seat (no wait, never a timer),
	// file + ack, cursor persisted across restarts. The Git store read
	// path above is unchanged and still serves history.
	if delivered, berrs := deliverBufferForLocalSeats(ctx, rooms, contactSelf); delivered > 0 || len(berrs) > 0 {
		intake.Delivered += delivered
		for _, e := range berrs {
			if chatbuffer.IsUnreachable(e) || IsBufferHeld(e) {
				intake.Held = append(intake.Held, fmt.Sprintf("meet-buffer-intake: %v", e))
			} else {
				failures = append(failures, e)
			}
		}
		slices.Sort(intake.Held)
	}
	slices.Sort(intake.Held)
	intake.Held = slices.Compact(intake.Held)
	return intake, errors.Join(failures...)
}

// admitOwnedStoreSender is the exception to a Git-backed room's fixed
// roster. The source must be the paired account's dedicated outposts store,
// whose Git write access is limited to that owner. Contact, visitor and
// member-shared circle rooms retain their own admission rules.
func admitOwnedStoreSender(ev SharedEvent, myHost string) error {
	_, host, qualified := bus.SplitSeatAddress(ev.From)
	if !qualified || ev.storage == "" || ev.contact != nil || ev.ChatCircle != "" ||
		strings.HasPrefix(ev.RoomID, visitorRoomPrefix) || !ev.ownsStorage {
		return storeSenderUnseated(ev)
	}
	if strings.EqualFold(host, myHost) || strings.EqualFold(host, ev.ownerProfileID) {
		return nil
	}
	owned, err := fleet.OwnedOutpost(host)
	if err != nil {
		return fmt.Errorf("%w; owned peer lookup failed (%v); run outpost peers status and retry bashy inbox", storeSenderUnseated(ev), err)
	}
	if owned == "" {
		return storeSenderUnseated(ev)
	}
	return nil
}

func storeSenderUnseated(ev SharedEvent) error {
	return fmt.Errorf("meet-storage-sender-not-seated: %q in room %s; use %s --file %s",
		ev.From, ev.RoomID, sharedStoreVerify(ev.storage, ev.ownsStorage || strings.HasPrefix(ev.RoomID, outpostChatPrefix)), quoteStorageArg(storeMessagePath(ev.RoomID, ev.ID)))
}

func sharedStoreVerify(store string, owner bool) string {
	if owner {
		return social.VerifyOwnerStorage
	}
	return social.VerifyStorageFix(store)
}

func quoteStorageArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
