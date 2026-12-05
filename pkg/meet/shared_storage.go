package meet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/qiangli/yoke/pkg/feed"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/social"
)

// SharedStorageAddresses supplies configured circle addresses before this host
// has a mirror room. Tests can supply an isolated store list.
var SharedStorageAddresses = contacts.CircleStorageAddresses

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
	host := storageHost()
	to := ev.To
	if !isAllSeats(to) {
		to = QualifySharedSeat(to, host)
	}
	msg := SharedEvent{
		ID: id, RoomID: st.ID, Topic: st.Topic, Roster: sharedRoster(st, host),
		From: QualifySharedSeat(ev.Speaker, host), To: to,
		Kind: ev.Kind, Body: bus.RedactCrossHostBody(ev.Text), At: ev.TS,
	}
	if c := st.ContactChat; c != nil {
		msg.ChatCircle, msg.Roster, msg.From, msg.To = c.Circle, c.roster(), c.Self, ""
	}
	if err := putSharedStorage(ctx, st.Storage, msg); err != nil {
		return fmt.Errorf("meet: post %s saved locally in %s: %w", id, st.ID, err)
	}
	return nil
}

func putSharedStorage(ctx context.Context, store string, msg SharedEvent) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("meet-storage-envelope: could not encode post %s: %w; inspect the room with bashy meet show %s", msg.ID, err, msg.RoomID)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := feed.PutGitStoreFile(ctx, store, storeMessagePath(msg.RoomID, msg.ID), data); err != nil {
		return fmt.Errorf("meet: [%s] could not publish post %s in %s: %w; use %s --write",
			social.StorageUnreachable, msg.ID, msg.RoomID, err, social.VerifyStorageFix(store))
	}
	return nil
}

func storeMessagePath(room, id string) string {
	return "rooms/" + room + "/msg/" + id + ".json"
}

// SharedStorageIntake is the result of one shared-storage intake pass: the
// posts filed from every configured store, plus the owner stores left
// pending because the own profile could not be read. A hold is reported
// here, never as an error, and only when an owner-store link or a local
// owner-store mirror exists; with no owner store configured the pass
// behaves exactly as when no owner store exists.
type SharedStorageIntake struct {
	Delivered int
	// Held names each held owner store with the read error and its fix.
	Held []string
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
	if SharedStorageAddresses != nil {
		for _, store := range SharedStorageAddresses() {
			if store != "" {
				stores[store] = struct{}{}
			}
		}
	}
	var failures []error
	profileCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	profile, profileErr := social.CircleStorageProfile(profileCtx)
	cancel()
	ownerAddress := ""
	if profileErr != nil {
		profileErr = fmt.Errorf("meet: [%s] could not read the paired profile: %w; check it with bashy profile show --json", social.StorageUnreachable, profileErr)
		// Fail closed on the owner store: without the own profile its
		// address cannot be identified or admitted, so its posts stay
		// pending and the read failure is held here instead of failing the
		// pass. Every other store is polled exactly as when no owner store
		// exists, and with no owner store configured nothing is held.
		for store := range ownerStores {
			intake.Held = append(intake.Held, fmt.Sprintf("meet-storage-intake: owner store %q held pending: %v", store, profileErr))
		}
	} else if address, err := social.OwnCircleStorage(profile, social.OutpostStorageCircle); err == nil {
		ownerAddress = address
		if address != "" {
			stores[address] = struct{}{}
			ownerStores[address] = true
		}
	}
	if len(stores) == 0 {
		return intake, errors.Join(failures...)
	}
	host := storageHost()
	loadMembership := sync.OnceValues(func() (chatMembership, error) { return loadChatMembership(ctx) })
	addresses := make([]string, 0, len(stores))
	for store := range stores {
		addresses = append(addresses, store)
	}
	slices.Sort(addresses)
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
		err := feed.VisitNewGitStoreFiles(ctx, store, "rooms", maxStoreEnvelope, func(path string, data []byte) error {
			parts := strings.Split(path, "/")
			if len(parts) < 3 || parts[2] != "msg" {
				return nil
			}
			var ev SharedEvent
			if data == nil || json.Unmarshal(data, &ev) != nil ||
				!validStoreID(ev.RoomID) || !validStoreID(ev.ID) || path != storeMessagePath(ev.RoomID, ev.ID) ||
				strings.TrimSpace(ev.From) == "" || (ev.Kind != "" && ev.Kind != "message") ||
				strings.TrimSpace(ev.Body) == "" || bus.ValidateCoordinationBody(ev.Body) != nil {
				return fmt.Errorf("meet-storage-envelope: invalid post %q; use %s --file %s",
					path, social.VerifyStorageFix(store), quoteStorageArg(path))
			}
			ev.storage = store
			ev.Session = ""
			ev.ownsStorage = ownerAddress == store
			if strings.HasPrefix(ev.RoomID, visitorRoomPrefix) {
				membership, err := loadMembership()
				if err != nil {
					return err
				}
				local, err := membership.authorizeVisitorRoom(&ev)
				if err != nil || !local {
					return err
				}
			} else if ev.ChatCircle != "" || strings.HasPrefix(ev.RoomID, contactChatPrefix) {
				membership, err := loadMembership()
				if err != nil {
					return err
				}
				local, err := membership.authorizeContactChat(&ev)
				if err != nil || !local {
					return err
				}
			}
			filed, err := DeliverShared(ev, host)
			if err != nil {
				return fmt.Errorf("meet-storage-intake: %s: %w; retry intake with bashy inbox", path, err)
			}
			if filed {
				intake.Delivered++
			}
			return nil
		})
		if err != nil {
			failures = append(failures, err)
		}
	}
	slices.Sort(intake.Held)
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
	if strings.EqualFold(host, myHost) {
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
		ev.From, ev.RoomID, social.VerifyStorageFix(ev.storage), quoteStorageArg(storeMessagePath(ev.RoomID, ev.ID)))
}

func quoteStorageArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
