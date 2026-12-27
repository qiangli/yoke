package room

// The room prune rod (story 9b2455a99009): membership cards whose
// processes are gone and which are older than the caller's window.
// PeekMembers already hides dead cards from readers; this rod is what
// actually removes their files, by hand, after a preview. A live card
// is never a candidate, and Apply re-reads every card and re-checks
// liveness and age under the claim lock before removing it — a card
// legitimately reclaimed in the meantime is left exactly where it is.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/prune"
)

// DefaultRoomPruneWindow applies when the caller sets no --older: a
// dead card younger than this is clutter from a session that may still
// be starting, not residue.
const DefaultRoomPruneWindow = 24 * time.Hour

// RoomPruner is the prune.Noun for room membership cards. Like the mb
// rod it remembers its preview options so Apply rechecks under them.
type RoomPruner struct{ opt prune.Options }

func (*RoomPruner) Name() string { return "room" }

func roomWindow(opt prune.Options) time.Duration {
	if opt.Older > 0 {
		return opt.Older
	}
	return DefaultRoomPruneWindow
}

// allCards reads every card file, including the dead ones PeekMembers
// hides, without creating or changing anything.
func allCards() ([]Card, error) {
	dir := filepath.Join(Dir(), "members")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Card
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if c, ok := readCard(filepath.Join(dir, e.Name())); ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// roomEligible is the one eligibility rule, used by preview and by
// Apply's recheck: processes gone, and joined longer ago than the window.
func roomEligible(c Card, opt prune.Options, now time.Time) bool {
	if cardAlive(c) || heldOutOfReach(c) {
		return false
	}
	joined, err := time.Parse(time.RFC3339, c.Joined)
	if err != nil {
		return false
	}
	return joined.Before(now.Add(-roomWindow(opt)))
}

func roomItem(c Card) prune.Item {
	line, _ := json.Marshal(c)
	return prune.Item{
		Noun:   "room",
		ID:     c.ID,
		Reason: fmt.Sprintf("joined %s; its processes are gone", c.Joined),
		Size:   int64(len(line) + 1),
	}
}

func (r *RoomPruner) DryRun(_ context.Context, opt prune.Options) ([]prune.Item, error) {
	r.opt = opt
	cards, err := allCards()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var items []prune.Item
	for _, c := range cards {
		if roomEligible(c, opt, now) {
			items = append(items, roomItem(c))
		}
	}
	return items, nil
}

// Apply removes exactly the requested cards that are still eligible,
// re-read under the claim lock at removal time.
func (r *RoomPruner) Apply(_ context.Context, items []prune.Item) (prune.Counts, error) {
	var counts prune.Counts
	if len(items) == 0 {
		return counts, nil
	}
	dir, err := membersDir()
	if err != nil {
		return counts, err
	}
	claimLock, err := lockMemberClaims(lockfile.Holder{
		Name: "room-prune", PID: os.Getpid(), Intent: "prune stale member cards",
	}, false)
	if err != nil {
		return counts, fmt.Errorf("room prune: member claims are busy; nothing removed: %w", err)
	}
	defer claimLock.Release()
	now := time.Now()
	for _, it := range items {
		path := memberPath(dir, it.ID)
		c, ok := readCard(path)
		if !ok {
			if legacy, safe := legacyMemberPath(dir, it.ID); safe {
				if lc, lok := readCard(legacy); lok {
					path, c, ok = legacy, lc, true
				}
			}
		}
		if !ok {
			continue // already gone; not ours to count
		}
		if !roomEligible(c, r.opt, now) {
			continue // reclaimed or no longer eligible: leave it
		}
		if err := os.Remove(path); err != nil {
			return counts, err
		}
		counts.Removed++
		counts.Bytes += roomItem(c).Size
	}
	return counts, nil
}

var _ prune.Noun = (*RoomPruner)(nil)
