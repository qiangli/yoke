package bus

// The mb prune rod (story 9b2455a99009): a manual, filterable rotation
// of the message board. Candidates are every post that satisfies all
// set filters AND the archive conditions (age, readers past them, and —
// unconditionally — no unread directed post). Removing a non-prefix set
// leaves holes in the live file, which is safe because the archive
// watermark is maintained as (highest seq ever assigned - live count):
// the next sequence PostMessageSeq hands out is always highest+1, so a
// survivor's seq is never reused. Preview lists exactly what Apply will
// archive; Apply rechecks each requested post under the board lock and
// archives only those still eligible, so a preview never becomes
// authority over a changed board.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/prune"
	"github.com/spf13/cobra"
)

// MBPruner is the prune.Noun for the message board. It remembers the
// options its DryRun previewed with, so Apply rechecks eligibility
// under exactly the filters the operator saw.
type MBPruner struct{ opt prune.Options }

func (*MBPruner) Name() string { return "mb" }

// mbWindow is the age gate: the caller's --older, or the board's own
// retention window when unset.
func mbWindow(opt prune.Options) time.Duration {
	if opt.Older > 0 {
		return opt.Older
	}
	return RetentionWindow()
}

// postMatchesAudience reports whether a post is for the named audience:
// a named recipient (or its role label), a broadcast for "all", or an
// audience selector field equal to the token.
func postMatchesAudience(p Post, token string) bool {
	token = strings.TrimSpace(token)
	if token == "" {
		return true
	}
	if p.To != "" {
		return p.To == token || RoleLabelFor(p.To) == token
	}
	if token == "all" {
		return true
	}
	if p.Audience != nil {
		for _, v := range []string{p.Audience.Tool, p.Audience.Provider, p.Audience.Family, p.Audience.Version, p.Audience.Role} {
			if v == token {
				return true
			}
		}
		if token == fmt.Sprintf("band %d", p.Audience.Band) && p.Audience.Band != 0 {
			return true
		}
	}
	return false
}

// mbEligible applies the prune filters and the archive conditions to one
// post. Age is the caller's window; the reader conditions are the same
// ones rotation uses, so an unread directed post is never eligible.
func mbEligible(p Post, opt prune.Options, readers []boardReaderState, audiences audienceSnapshot, now time.Time) bool {
	at, err := time.Parse(time.RFC3339, p.At)
	if err != nil || !at.Before(now.Add(-mbWindow(opt))) {
		return false
	}
	if opt.Author != "" && p.From != opt.Author {
		return false
	}
	if opt.Audience != "" && !postMatchesAudience(p, opt.Audience) {
		return false
	}
	if opt.BeforeSeq > 0 && p.Seq >= opt.BeforeSeq {
		return false
	}
	return canArchivePost(p, readers, now, mbWindow(opt), audiences)
}

// mbCandidates is the preview selection: every qualifying post.
func mbCandidates(posts []Post, opt prune.Options, now time.Time) []Post {
	readers := boardReaderStates()
	audiences := newAudienceSnapshot()
	var out []Post
	for _, p := range posts {
		if mbEligible(p, opt, readers, audiences, now) {
			out = append(out, p)
		}
	}
	return out
}

func mbItem(p Post) prune.Item {
	line, _ := json.Marshal(p)
	return prune.Item{
		Noun:   "mb",
		ID:     fmt.Sprintf("mb:%d", p.Seq),
		Reason: fmt.Sprintf("posted %s by %s to %s; every current reader has read past it", p.At, p.From, p.Audiences()),
		Size:   int64(len(line) + 1),
	}
}

func (m *MBPruner) DryRun(_ context.Context, opt prune.Options) ([]prune.Item, error) {
	m.opt = opt
	posts, err := Posts()
	if err != nil {
		return nil, err
	}
	selected := mbCandidates(posts, opt, time.Now())
	items := make([]prune.Item, 0, len(selected))
	for _, p := range selected {
		items = append(items, mbItem(p))
	}
	return items, nil
}

// Apply archives exactly the requested items that are still the
// eligible prefix of the board, rechecked under the board lock.
func (m *MBPruner) Apply(_ context.Context, items []prune.Item) (prune.Counts, error) {
	var counts prune.Counts
	if len(items) == 0 {
		return counts, nil
	}
	want := make(map[int64]bool, len(items))
	for _, it := range items {
		var seq int64
		if _, err := fmt.Sscanf(it.ID, "mb:%d", &seq); err == nil {
			want[seq] = true
		}
	}
	lock, err := lockfile.TryAcquire(boardLockPath(), lockfile.Holder{
		Name: "mb-prune", PID: os.Getpid(), Intent: "prune board posts",
	})
	if err != nil {
		return counts, fmt.Errorf("mb prune: board is busy; nothing removed: %w", err)
	}
	defer lock.Release()

	posts, err := Posts()
	if err != nil {
		return counts, err
	}
	// Recheck under the very filters the preview used (kept on the
	// noun by DryRun): a requested post that no longer qualifies is
	// simply left where it is.
	now := time.Now()
	readers := boardReaderStates()
	audiences := newAudienceSnapshot()
	opt := m.opt
	var toArchive, remaining []Post
	for _, p := range posts {
		if want[p.Seq] && mbEligible(p, opt, readers, audiences, now) {
			toArchive = append(toArchive, p)
		} else {
			remaining = append(remaining, p)
		}
	}
	if len(toArchive) == 0 {
		return counts, nil
	}
	if err := appendToArchive(toArchive); err != nil {
		return counts, err
	}
	if err := rewritePosts(remaining); err != nil {
		return counts, err
	}
	if err := writeArchiveWatermark(watermarkFor(posts, remaining)); err != nil {
		return counts, err
	}
	for _, p := range toArchive {
		counts.Removed++
		counts.Bytes += mbItem(p).Size
	}
	return counts, nil
}

// newMBPruneCmd mounts `mb prune` on the message-board verb.
func newMBPruneCmd() *cobra.Command {
	return prune.NewNounCommand(&MBPruner{})
}

var _ prune.Noun = (*MBPruner)(nil)
