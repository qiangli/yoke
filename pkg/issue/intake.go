package issue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/internal/textfence"
)

const feedbackOrigin = "feedback:"

// Filed identifies the todo and gives the number of reports it represents.
type Filed struct {
	ID      string
	Created bool
	Count   int
}

// Route is an optional callback installed by triage at startup. It runs after
// the todo is saved and the store lock is released, including on repeats.
var Route func(ctx context.Context, f Filed, is Issue) error

// File records a report in the supplied todo store. If routing fails, File
// returns the saved result along with the routing error.
func File(ctx context.Context, store *Store, is Issue) (Filed, error) {
	f, err := file(ctx, store, is)
	if err == nil && Route != nil {
		err = Route(ctx, f, is)
	}
	return f, err
}

func file(ctx context.Context, store *Store, is Issue) (Filed, error) {
	kind, priority := is.Kind, ""
	switch kind {
	case "runtime":
		kind, priority = KindBug, "p0"
	case KindBug, KindFeature:
	default:
		return Filed{}, fmt.Errorf("issue: invalid kind %q", kind)
	}
	normalized := strings.Join(strings.Fields(is.Text), " ")
	if normalized == "" {
		return Filed{}, fmt.Errorf("issue: report text is required")
	}
	signature := is.Signature
	if signature == "" {
		signature = strings.ToLower(normalized)
	}
	sum := sha256.Sum256([]byte(signature))
	id := "fb-" + hex.EncodeToString(sum[:6])

	if err := ctx.Err(); err != nil {
		return Filed{}, err
	}
	if err := os.MkdirAll(store.Dir(), 0o755); err != nil {
		return Filed{}, err
	}
	dir, err := filepath.Abs(store.Dir())
	if err != nil {
		return Filed{}, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return Filed{}, err
	}
	// Keep the lock outside the store, which can be a tracked repo directory.
	cache, err := os.UserCacheDir()
	if err != nil {
		return Filed{}, err
	}
	storeKey := sha256.Sum256([]byte(dir))
	lockPath := filepath.Join(cache, "bashy", "feedback-locks", hex.EncodeToString(storeKey[:])+".lock")
	lock, err := lockfile.AcquireWithin(lockPath, 3*time.Second, lockfile.Holder{Intent: "file feedback todo"})
	if err != nil {
		return Filed{}, err
	}
	defer lock.Release()
	if err := ctx.Err(); err != nil {
		return Filed{}, err
	}
	path, err := store.find(id)
	if err != nil {
		return Filed{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return Filed{}, err
		}
		item, err := Parse(data)
		if err != nil {
			return Filed{}, err
		}
		line, rest, _ := strings.Cut(item.Body, "\n")
		counter, hasPrefix := strings.CutPrefix(line, "seen ")
		number, _, hasTimestamp := strings.Cut(counter, " times, last at ")
		count, err := strconv.Atoi(number)
		if !hasPrefix || !hasTimestamp || err != nil || count < 1 {
			count, rest = 1, item.Body
		}
		count++
		if is.Count > count {
			count = is.Count // an aggregate source reports how many it has seen
		}
		item.Body = fmt.Sprintf("seen %d times, last at %s\n%s", count, now, rest)
		if _, err := store.Save(item); err != nil {
			return Filed{}, err
		}
		return Filed{ID: id, Count: count}, nil
	}

	title, _, _ := strings.Cut(strings.TrimSpace(is.Text), "\n")
	runes := []rune(strings.Join(strings.Fields(title), " "))
	title = string(runes)
	if len(runes) > 100 {
		title = string(runes[:100]) + "…"
	}
	seen := 1
	if is.Count > seen {
		seen = is.Count
	}
	body := fmt.Sprintf("seen %d times, last at %s\n\nTier: %q\nRef: %q\n\n%s",
		seen, now, is.Tier, is.Ref, textfence.FenceUntrusted("REQUEST", is.Text))
	_, err = AddTodo(store, &Issue{Title: title, Body: body, Priority: priority, Status: "todo"}, func(it *Issue) {
		it.ID, it.Kind = id, kind
		it.Origin, it.Reporter = feedbackOrigin+is.Source, is.Reporter
	})
	if err != nil {
		return Filed{}, err
	}
	return Filed{ID: id, Created: true, Count: seen}, nil
}
