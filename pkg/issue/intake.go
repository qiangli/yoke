package issue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	// Reopened is true when the report recurred on a todo closed as done:
	// the fix did not hold, so the todo is open again and routed as news.
	Reopened  bool
	Promoted  bool // second sighting of a parked item
	Unchanged bool // the same source snapshot was already filed
}

// Route is an optional callback installed by triage at startup. It runs after
// the todo is saved and the store lock is released, including on repeats.
var Route func(ctx context.Context, f Filed, is Issue) error

// RouteBashyTriage is installed by the host autonomy router. A handled report
// uses that router in place of an ordinary triage card.
var RouteBashyTriage func(ctx context.Context, store *Store, todoID string) (id string, handled bool, err error)

// BashySourceLabel identifies reports about the Bashy source itself.
const BashySourceLabel = "bashy-source"

// BashyRepairBranchPrefix identifies Bashy source repair PRs in the PR lane.
const BashyRepairBranchPrefix = "bashy-repair/"

type triageStoreKey struct{}

// TriageStore returns the exact store used to file a report during routing.
func TriageStore(ctx context.Context) *Store {
	store, _ := ctx.Value(triageStoreKey{}).(*Store)
	return store
}

// File records a report in the supplied todo store. If routing fails, File
// returns the saved result along with the routing error.
func File(ctx context.Context, store *Store, is Issue) (Filed, error) {
	f, err := file(ctx, store, is)
	if err != nil {
		return f, err
	}
	if !f.Unchanged && Route != nil {
		err = Route(context.WithValue(ctx, triageStoreKey{}, store), f, is)
	}
	// The ordinary triage adapter only raises new or reopened reports.
	// Give a previously saved source report another chance if routing failed.
	if err == nil && !f.Created && !f.Reopened && is.App == "" && slices.Contains(is.Labels, BashySourceLabel) && RouteBashyTriage != nil {
		_, _, err = RouteBashyTriage(ctx, store, f.ID)
	}
	return f, err
}

func file(ctx context.Context, store *Store, is Issue) (Filed, error) {
	kind, priority := is.Kind, ""
	switch kind {
	case "runtime":
		kind, priority = KindBug, "p0"
	case KindUpgrade:
		if is.Signature == "" || !slices.Contains([]string{"p0", "p1", "p2", "p3"}, is.Priority) {
			return Filed{}, fmt.Errorf("issue: supply an upgrade signature and priority p0 to p3")
		}
		priority = is.Priority
	default:
		if !ValidWord(kind) {
			return Filed{}, fmt.Errorf("issue: invalid kind %q; use a lowercase word such as idea (see bashy todo kinds)", kind)
		}
	}
	normalized := strings.Join(strings.Fields(is.Text), " ")
	if normalized == "" {
		return Filed{}, fmt.Errorf("issue: report text is required")
	}
	signature := is.Signature
	if signature == "" {
		signature = strings.ToLower(normalized)
	}
	id := feedbackID(signature)

	if err := ctx.Err(); err != nil {
		return Filed{}, err
	}
	if err := os.MkdirAll(store.Dir(), 0o755); err != nil {
		return Filed{}, err
	}
	lock, err := store.feedbackLock()
	if err != nil {
		return Filed{}, err
	}
	defer lock.Release()
	if err := ctx.Err(); err != nil {
		return Filed{}, err
	}
	item, err := store.Finding(id)
	if err != nil {
		return Filed{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if item != nil {
		line, rest, _ := strings.Cut(item.Body, "\n")
		counter, hasPrefix := strings.CutPrefix(line, "seen ")
		number, _, hasTimestamp := strings.Cut(counter, " times, last at ")
		count, err := strconv.Atoi(number)
		if !hasPrefix || !hasTimestamp || err != nil || count < 1 {
			count, rest = 1, item.Body
		}
		// A plain recurrence is tallied on this host, not in the committed
		// file (see seenTally): the larger of the two is the count so far.
		if local := readSeen(store, id); local > count {
			count = local
		}
		if is.Snapshot != "" && is.Snapshot == item.Snapshot {
			return Filed{ID: id, Unchanged: true, Count: count}, nil
		}
		promoted := item.Triage == "park" && item.Status == "blocked" && count == 1
		count++
		if is.Count > count {
			count = is.Count // an aggregate source reports how many it has seen
		}
		// A report that comes back after the todo was closed as done means the
		// fix did not hold (Sprint 824 S12, loop link L1): reopen it, say so,
		// and raise its priority one step. A wontfix stays closed: that was a
		// decision, and the count still records the recurrence.
		reopened := item.Status == "done"
		// Nothing about the record changes but the tally: keep the file as
		// it is. Rewriting it left every shared checkout with uncommitted
		// files nobody made, and a commit per count carries no information.
		// The file's counter is brought up to date the next time the record
		// itself changes (reopened, promoted, new snapshot).
		if !reopened && !promoted && is.Snapshot == item.Snapshot && writeSeen(store, id, count, now) == nil {
			return Filed{ID: id, Count: count}, nil
		}
		if promoted {
			item.Status = "todo"
		}
		if reopened || promoted {
			item.Triage = ""
		}
		if reopened {
			item.FixFailures++
			item.Status = "todo"
			item.Priority = raisePriority(item.Priority)
			item.Closed, item.Resolution, item.ClosedBy = nil, "", ""
			rest = fmt.Sprintf("recurred after fix at %s\n%s", now, rest)
		}
		item.Body = fmt.Sprintf("seen %d times, last at %s\n%s", count, now, rest)
		item.Snapshot = is.Snapshot
		if _, err := store.Save(item); err != nil {
			return Filed{}, err
		}
		_ = writeSeen(store, id, count, now)
		return Filed{ID: id, Count: count, Reopened: reopened, Promoted: promoted}, nil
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
	finding := &Issue{Title: title, Body: body, Priority: priority, Status: "todo"}
	if parent, ok := strings.CutPrefix(is.Ref, "todo:"); ok {
		p, err := store.Resolve(parent)
		if err != nil {
			return Filed{}, fmt.Errorf("feedback parent: %w; choose a parent from bashy todo list", err)
		}
		finding.Parent, finding.Depth = p.ID, p.Depth+1
	}
	_, err = AddTodo(store, finding, func(it *Issue) {
		it.ID, it.Kind, it.Snapshot = id, kind, is.Snapshot
		it.Origin, it.Reporter = feedbackOrigin+is.Source, is.Reporter
		it.Labels = is.Labels
	})
	if err != nil {
		return Filed{}, err
	}
	return Filed{ID: id, Created: true, Count: seen}, nil
}

func feedbackID(signature string) string {
	sum := sha256.Sum256([]byte(signature))
	return "fb-" + hex.EncodeToString(sum[:6])
}

// SnapshotCurrent checks a proposed snapshot without creating a store or taking
// a write lock. File repeats the check under its lock when applying it.
func SnapshotCurrent(store *Store, is Issue) (bool, error) {
	if is.Snapshot == "" {
		return false, nil
	}
	item, err := store.Finding(feedbackID(is.Signature))
	return item != nil && item.Snapshot == is.Snapshot, err
}

// Finding reads a full intake ID without scanning and parsing the entire list.
// A missing item returns nil, nil.
func (store *Store) Finding(id string) (*Issue, error) {
	path, err := store.find(id)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || path == "" {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// raisePriority moves a priority one step up (p3 -> p2 -> p1 -> p0); an
// unset priority becomes p2, and p0 stays p0.
func raisePriority(p string) string {
	switch p {
	case "p0", "p1":
		return "p0"
	case "p2":
		return "p1"
	case "p3":
		return "p2"
	default:
		return "p2"
	}
}

// NeedsTriage filters the triage queue against the current todo, including
// stories linked or assigned after filing.
func (it *Issue) NeedsTriage() bool {
	return it.Triage == "" && it.Status == "todo" && it.Sprint == 0 && it.SprintID == "" && it.Assignee == "" &&
		(strings.HasPrefix(it.Origin, feedbackOrigin) || (it.Parent != "" && it.Depth > 0))
}

// RouteFinding puts a standalone agent finding on the same queue as feedback.
func RouteFinding(ctx context.Context, st *Store, it *Issue, app string) error {
	if Route == nil || it.Depth == 0 || !it.NeedsTriage() {
		return nil
	}
	return Route(context.WithValue(ctx, triageStoreKey{}, st), Filed{ID: it.ID, Created: true, Count: 1},
		Issue{App: app, Kind: it.Kind, Text: it.Title, Reporter: it.Reporter, Source: "todo"})
}

func (store *Store) feedbackLock() (*lockfile.Lock, error) {
	dir, err := filepath.Abs(store.Dir())
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	// Keep the lock outside the store, which can be a tracked repo directory.
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	storeKey := sha256.Sum256([]byte(dir))
	lockPath := filepath.Join(cache, "bashy", "feedback-locks", hex.EncodeToString(storeKey[:])+".lock")
	return lockfile.AcquireWithin(lockPath, 3*time.Second, lockfile.Holder{Intent: "file feedback todo"})
}

// UpdateFinding rechecks the stored finding under the intake lock so a
// concurrent sighting cannot be overwritten by a seat's earlier snapshot.
func (store *Store) UpdateFinding(id string, apply func(*Issue) error) error {
	lock, err := store.feedbackLock()
	if err != nil {
		return err
	}
	defer lock.Release()
	it, err := store.Finding(id)
	if err != nil {
		return err
	}
	if it == nil || it.ID != id || !it.NeedsTriage() {
		return fmt.Errorf("finding changed during triage; inspect bashy todo show %s", id)
	}
	if err := apply(it); err != nil {
		return err
	}
	_, err = store.Save(it)
	return err
}

// seenTally is where this host keeps how many times a feedback record has
// recurred: $BASHY_HOME/feedback/seen/STORE/ID, one line "COUNT<TAB>LAST".
// STORE is a digest of the store's directory, so two checkouts never share a
// tally. A Go test binary that set no BASHY_HOME keeps its tallies under the
// system temporary directory, never in the host's own state.
func seenTally(store *Store, id string) string {
	home := os.Getenv("BASHY_HOME")
	if home == "" {
		if strings.HasSuffix(os.Args[0], ".test") {
			home = filepath.Join(os.TempDir(), "bashy-feedback-seen-test")
		} else if h, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(h, ".bashy")
		} else {
			return ""
		}
	}
	dir := store.Dir()
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	sum := sha256.Sum256([]byte(dir))
	return filepath.Join(home, "feedback", "seen", hex.EncodeToString(sum[:8]), id)
}

// Seen is how many times a feedback record has been seen: the counter in
// its body or this host's tally, whichever is larger. A plain recurrence
// raises only the tally, so the body alone can be behind.
func Seen(store *Store, item *Issue) int {
	if item == nil {
		return 0
	}
	line, _, _ := strings.Cut(item.Body, "\n")
	counter, _ := strings.CutPrefix(line, "seen ")
	number, _, _ := strings.Cut(counter, " times, last at ")
	count, err := strconv.Atoi(number)
	if err != nil || count < 1 {
		count = 0
	}
	if local := readSeen(store, item.ID); local > count {
		count = local
	}
	return count
}

func readSeen(store *Store, id string) int {
	path := seenTally(store, id)
	if path == "" {
		return 0
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	number, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\t")
	count, err := strconv.Atoi(number)
	if err != nil || count < 1 {
		return 0
	}
	return count
}

func writeSeen(store *Store, id string, count int, last string) error {
	path := seenTally(store, id)
	if path == "" {
		return fmt.Errorf("issue: no host state directory for the recurrence tally")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(count)+"\t"+last+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
