// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

// Package todo is the STEWARD'S task list — level 1 of the tracking hierarchy:
//
//	issue  — per repo, COMMITTED backlog (what is wrong/wanted). pkg/issue.
//	sprint — cross-repo, what a conductor is planning now.
//	todo   — per HOST/USER, personal + non-committed. THIS package.
//
// It fills the one level nothing owned: the steward's own running list of what it
// is doing across all repos and all threads — the equivalent of a human's todo-list
// app. A conductor/fixer keeps its own list under its own owner; a human uses the
// default. Same tool, one vocabulary.
//
// It reuses the issue register's record format and store verbatim (YAML-frontmatter
// markdown, content-addressed ids, resolve-by-prefix) — see pkg/issue — but rooted
// at ~/.bashy/todo/<owner>/ (home, not a repo; not committed) and with its own
// status vocabulary. Not a new model or app: the same one at a different scope.
package todo

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/scope"
	"github.com/qiangli/yoke/pkg/src/home"
)

// Statuses — a personal task's lifecycle. Unlike the committed issue register (which
// delegates "in progress"/"done" to weave so there is one source of truth), a
// steward/human todo OWNS its own execution, so doing/done are first-class here.
const (
	StatusTodo      = "todo"      // not started
	StatusReady     = "ready"     // prepared: reviewed against what exists, triaged, sized, briefed; not started
	StatusAssigned  = "assigned"  // delegated to an agent — in that agent's hands (auto-set)
	StatusDoing     = "doing"     // in progress by ME (the steward/human works it directly)
	StatusSubmitted = "submitted" // the worker handed it in; waiting on the manager to accept or reject
	StatusBlocked   = "blocked"   // waiting on something else
	StatusKnown     = "known"     // known issue, worked around, tracked until it expires
	StatusDone      = "done"      // completed
	StatusWontfix   = "wontfix"   // closed by decision, nothing delivered
)

var statuses = []string{StatusTodo, StatusReady, StatusAssigned, StatusDoing, StatusSubmitted, StatusBlocked, StatusKnown, StatusDone, StatusWontfix}

// IsClosed reports whether a status ends an item's life: done (delivered),
// wontfix (closed by decision, nothing delivered) or the issue register's
// closed. Every "is it still open" check goes through here, so a wontfix
// item closes a sprint story, a goal item and a list exactly like done —
// without claiming a delivery.
func IsClosed(status string) bool {
	return status == StatusDone || status == StatusWontfix || status == issue.StatusClosed
}

// IsOpen reports whether a status counts as open work: neither closed nor a
// tracked known issue. Known issues carry a workaround and an expiry, so they
// stay out of the open-work queue without being closed.
func IsOpen(status string) bool {
	return !IsClosed(status) && status != StatusKnown
}

var todoAgentCatalog = func() *fleet.Catalog { return fleet.New() }

func canonicalAssignee(name string) (string, error) {
	n := strings.TrimSpace(name)
	if n == "" {
		return "", nil
	}
	// An assignee is a principal that can OWN the item — an agent or a person.
	// It used to be agents only, which refused every human by construction while
	// the message board accepted the same name, so an assigned human was both
	// addressable and unassignable. See fleet.CanonicalPrincipal.
	canonical, _, err := todoAgentCatalog().ResolvePrincipal(n)
	switch {
	case errors.Is(err, fleet.ErrPrincipalAmbiguous):
		// Ambiguous is not unknown: the name is real and answers for more than
		// one principal, so the fix is to qualify it, never to register it again.
		return "", fmt.Errorf("todo: assignee %q is ambiguous — more than one registered principal answers to it; qualify it", n)
	case err != nil:
		return "", fmt.Errorf("todo: assignee %q owns nothing here — %s", n, fleet.UnknownPrincipalHint(n))
	}
	return canonical, nil
}

// ValidStatus reports whether s is a known todo status.
func ValidStatus(s string) bool { return slices.Contains(statuses, s) }

// Statuses returns the status vocabulary.
func Statuses() []string { return append([]string(nil), statuses...) }

// DefaultOwner is the steward's list — the host's on-shift agent.
const DefaultOwner = "steward"

// Root is the host-scoped base directory (<bashy home>/todo: $BASHY_HOME/todo,
// else ~/.bashy/todo). BASHY_TODO_DIR overrides it (tests, non-standard homes).
func Root() (string, error) {
	if d := strings.TrimSpace(os.Getenv("BASHY_TODO_DIR")); d != "" {
		return d, nil
	}
	if h := strings.TrimSpace(os.Getenv("BASHY_HOME")); h != "" {
		return filepath.Join(h, "todo"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".bashy", "todo"), nil
}

// SanitizeOwner reduces an owner to one safe path segment (no traversal),
// defaulting to the steward's list when empty.
func SanitizeOwner(owner string) string {
	if s := scope.SanitizeSegment(owner); s != "" {
		return s
	}
	return DefaultOwner
}

// RepoSub is the committed per-repo todo list's location: docs/todo/, inside the repo
// and CHECKED IN. It is the formal, structured replacement for an ad-hoc TODO.md — a
// human- and git-visible directory of one file per item that travels with the clone,
// shows up in diffs, and is the single per-repo tracker (`bashy todo --repo`). Visible
// on purpose (not hidden under .bashy/), because it replaces the file a human reads.
const RepoSub = "docs/todo"

// UserStore returns the host-scoped personal store (~/.bashy/todo/<owner>/).
func UserStore(owner string) (*issue.Store, error) {
	root, err := Root()
	if err != nil {
		return nil, err
	}
	return &issue.Store{Root: root, Sub: OwnerSubdir(owner)}, nil
}

// UserStoreAt returns the owner's personal store under the supplied bashy home.
// BASHY_TODO_DIR takes precedence, as it does for UserStore.
func UserStoreAt(home, owner string) (*issue.Store, error) {
	if home == "" || strings.TrimSpace(os.Getenv("BASHY_TODO_DIR")) != "" {
		return UserStore(owner)
	}
	return &issue.Store{Root: filepath.Join(home, "todo"), Sub: OwnerSubdir(owner)}, nil
}

// AppRoot is a shaped app's issue root in the bashy home: <home>/shape/APP,
// beside the owner's rules for that app (yoke ask). Its list is the standard
// <root>/docs/todo layout, so `todo --app APP` and `todo --base-dir ROOT`
// address the same store (Sprint 812).
func AppRoot(bashyHome, app string) string {
	if bashyHome == "" {
		bashyHome = home.Home()
	}
	return filepath.Join(bashyHome, "shape", app)
}

// AppStore is the issue store of one shaped app (AppRoot, docs/todo): the
// queue every issue detector files into and the triage seat reads.
func AppStore(bashyHome, app string) *issue.Store {
	return &issue.Store{Root: AppRoot(bashyHome, app), Sub: RepoSub}
}

// RepoStore returns the committed per-repo store (<repoRoot>/.bashy/todo/).
func RepoStore(repoRoot string) *issue.Store {
	return &issue.Store{Root: repoRoot, Sub: RepoSub}
}

// FindGitRoot walks up from the current directory for a `.git` entry.
func FindGitRoot() (string, bool) { return scope.FindGitRoot() }

// ResolveStore picks the store via the shared scope resolver (the same rule kb
// uses). The DEFAULT (no flag) auto-detects: THIS repo's docs/todo/ inside a git
// repo, else the personal host list. --base-dir travels to another repo, --user
// forces the personal list, --repo forces the repo list. It returns the store
// and a short human label for the scope.
func ResolveStore(owner string, forceRepo, forceUser bool, baseDir string) (*issue.Store, string, error) {
	if owner == "" {
		owner = DefaultOwner
	}
	sc, err := scope.Resolve(scope.Options{
		RepoSub:   RepoSub,
		Owner:     owner,
		HostDir:   Root,
		ForceRepo: forceRepo,
		ForceUser: forceUser,
		BaseDir:   baseDir,
	})
	if err != nil {
		return nil, "", err
	}
	if sc.Kind == scope.KindUser {
		sc.Sub = OwnerSubdir(owner)
	}
	return &issue.Store{Root: sc.Root, Sub: sc.Sub}, sc.Label(), nil
}

// Add files a new todo item (status: todo) into the given store. It files via Save
// directly rather than issue.Add, because the committed issue REGISTER deliberately
// births every issue "open" (triage is a separate act) — a todo, personal or checked
// in, has no triage step, so it is born ready in its own vocabulary.
func Add(st *issue.Store, title, body, priority string, due *time.Time, recurring, assignee string) (*issue.Issue, error) {
	return addPrepared(st, title, body, priority, due, recurring, assignee, nil)
}

// AddWith is Add with a hook that fills the item (id, links, extension fields)
// before the single save, so a caller that links an item to another system never
// leaves a half-linked record behind between a create and a second save.
func AddWith(st *issue.Store, title, body, priority string, due *time.Time, recurring, assignee string, prepare func(*issue.Issue)) (*issue.Issue, error) {
	return addPrepared(st, title, body, priority, due, recurring, assignee, prepare)
}

// addPrepared sets CLI metadata before the single save, so a failed save
// never leaves behind an unlinked version of a sprint story.
func addPrepared(st *issue.Store, title, body, priority string, due *time.Time, recurring, assignee string, prepare func(*issue.Issue)) (*issue.Issue, error) {
	if strings.TrimSpace(title) == "" {
		return nil, fmt.Errorf("a title is required")
	}
	if err := ValidateCadence(recurring); err != nil {
		return nil, err
	}
	assignee, err := canonicalAssignee(assignee)
	if err != nil {
		return nil, err
	}
	status := StatusTodo
	if assignee != "" {
		status = StatusAssigned
	}
	return issue.AddTodo(st, &issue.Issue{
		Title: title, Body: body, Priority: priority, Due: due,
		Recurring: recurring, Assignee: assignee, Status: status,
	}, prepare)
}

// PriorityRank maps a priority tier to a sort rank where LOWER is more urgent:
// p0 < p1 < p2 < p3 < unset. Used by `todo list --by-priority` so the most
// urgent tasks surface first; ties fall through to the running number (Seq).
func PriorityRank(p string) int {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "p0":
		return 0
	case "p1":
		return 1
	case "p2":
		return 2
	case "p3":
		return 3
	default:
		return 4 // unset / unrecognized sorts after every explicit tier
	}
}

// MaxSeq is the highest running number assigned in the store (0 if none).
func MaxSeq(st *issue.Store) (int, error) {
	return st.MaxSeq()
}

// EnsureSeq backfills a stable running number onto any items that predate the Seq
// field, in creation order, so a store always shows consistent numbers. Idempotent —
// a no-op once every item has one.
func EnsureSeq(st *issue.Store) error {
	items, err := st.List()
	if err != nil {
		return err
	}
	max := 0
	var missing []*issue.Issue
	for _, it := range items {
		if it.Seq > max {
			max = it.Seq
		}
		if it.Seq == 0 {
			missing = append(missing, it)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i].Created.Before(missing[j].Created) })
	for _, it := range missing {
		max++
		it.Seq = max
		if _, err := st.Save(it); err != nil {
			return err
		}
	}
	return nil
}

// ResolveRef resolves a reference that may be a running NUMBER (Seq, e.g. "3") or a
// content-id PREFIX (git-style, e.g. "a1148df4"). A bare positive integer is tried as
// a number first — the short handle a human reads off `todo list`.
//
// The two namespaces overlap: a hex content-id prefix can be all decimal digits (e.g.
// "580789"), so it parses as an integer yet is really an id. When no task carries the
// requested Seq, fall back to resolving the ref as an id prefix before giving up —
// otherwise an all-digit id prefix is misrouted to a Seq lookup that can never match.
func ResolveRef(st *issue.Store, ref string) (*issue.Issue, error) {
	ref = strings.TrimSpace(ref)
	if n, err := strconv.Atoi(ref); err == nil && n > 0 {
		items, err := st.List()
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if it.Seq == n {
				return it, nil
			}
		}
		if it, err := st.Resolve(ref); err == nil {
			return it, nil
		}
		return nil, fmt.Errorf("no task with number %d (run `bashy todo list`)", n)
	}
	return st.Resolve(ref)
}

// SetStatus moves an item to a new status (done stamps Closed).
func SetStatus(st *issue.Store, ref, status string) (*issue.Issue, error) {
	return SetStatusWith(st, ref, status, nil)
}

// SetStatusWith moves an item to a new status with an optional prepare hook
// applied before the single save (e.g. setting workaround and expires when
// moving an item to StatusKnown).
func SetStatusWith(st *issue.Store, ref, status string, prepare func(*issue.Issue)) (*issue.Issue, error) {
	if !ValidStatus(status) {
		return nil, fmt.Errorf("unknown status %q (want one of: %s)", status, strings.Join(statuses, ", "))
	}
	// Each of the two Sprint 908 states has exactly one writer, so its
	// record (who, when, digest) can never be skipped.
	switch status {
	case StatusReady:
		return nil, fmt.Errorf("status ready is set only by preparing the story, which records who, when and a digest of its text — run `bashy todo prepare %s`", ref)
	case StatusSubmitted:
		return nil, fmt.Errorf("status submitted is set only by handing in evidence — run `bashy sprint submit <sprint> %s -m \"<evidence>\"`", ref)
	}
	it, err := ResolveRef(st, ref)
	if err != nil {
		return nil, err
	}
	if status == StatusDone && it.Sprint != 0 {
		return nil, fmt.Errorf("sprint story %s cannot close through generic todo; submit delivery evidence, then the manager runs `bashy sprint accept %d %s -m \"<verified evidence>\"`", it.ID, it.Sprint, it.ID)
	}
	if status == StatusAssigned {
		assignee, err := canonicalAssignee(it.Assignee)
		if err != nil {
			return nil, err
		}
		if assignee == "" {
			return nil, fmt.Errorf("todo: assigned status requires an owner (assignee) — pass --owner NAME from `bashy agent list`")
		}
		it.Assignee = assignee
	}

	// A recurring item reopens on completion INSTEAD of closing — but only
	// when its cadence is its own. An item bound to a sprint takes its cadence
	// from that sprint's cycle (`bashy sprint advance`), and reopening here
	// would erase the very completion the cycle record has to attest: this
	// branch never stamps Closed/ClosedBy, so the tenth iteration is
	// indistinguishable from the first. Reaching a success state through the
	// absence of evidence is the one thing the fleet-evidence invariant
	// forbids, so a sprint story closes honestly and `advance` reopens it.
	wasClosed := IsClosed(it.Status)
	reopeningRecurring := status == StatusDone && it.Recurring != "" && it.Sprint == 0
	closing := !wasClosed && !reopeningRecurring && IsClosed(status)
	verb := "todo " + status
	if closing && StoryClosePreflight != nil {
		if err := StoryClosePreflight(st, it, verb); err != nil {
			return nil, err
		}
	}
	if reopeningRecurring {
		it.Status = StatusTodo
		base := time.Now().UTC()
		if it.Due != nil {
			base = *it.Due
		}
		if next, err := advanceCadence(base, it.Recurring); err == nil {
			it.Due = &next
		}
	} else {
		it.Status = status
		if IsClosed(status) {
			now := time.Now().UTC()
			it.Closed = &now
		} else {
			it.Closed = nil
		}
	}
	if prepare != nil {
		prepare(it)
	}
	if _, err := st.Save(it); err != nil {
		return nil, err
	}
	if closing && (it.Assignee == "" || strings.EqualFold(it.Assignee, coord.Self().Name)) {
		if err := coord.Release(coord.DefaultDir(), coord.Self()); err != nil {
			return it, fmt.Errorf("todo closed but repo claim remains: %w; run bashy claim release", err)
		}
	}
	if closing && StoryClosed != nil {
		if err := StoryClosed(st, it, verb); err != nil {
			return it, err
		}
	}
	return it, nil
}

// Remove drops an item outright.
func Remove(st *issue.Store, ref string) (*issue.Issue, error) {
	it, err := ResolveRef(st, ref)
	if err != nil {
		return nil, err
	}
	return it, st.Remove(it)
}

// IsOverdue reports whether an item's due date is in the past. Closed and
// known items are never overdue, and a nil due date is never overdue.
func IsOverdue(it *issue.Issue) bool {
	if !IsOpen(it.Status) || it.Due == nil {
		return false
	}
	return it.Due.Before(time.Now().UTC())
}

// ParseExpires validates and normalizes an expiry specification for a known
// issue: an ISO date (YYYY-MM-DD), timestamp (YYYY-MM-DDTHH:MM or RFC3339), or
// relative offset (+Nd, +Nh, +duration). Empty clears the expiry.
func ParseExpires(s string) (string, error) {
	return parseExpiresAt(s, time.Now().UTC())
}

func parseExpiresAt(s string, now time.Time) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if strings.HasPrefix(s, "+") {
		rest := s[1:]
		if strings.HasSuffix(rest, "d") {
			days, err := strconv.Atoi(rest[:len(rest)-1])
			if err != nil {
				return "", fmt.Errorf("invalid relative expiry days: %s", s)
			}
			return now.UTC().AddDate(0, 0, days).Format("2006-01-02"), nil
		}
		if strings.HasSuffix(rest, "h") {
			hours, err := strconv.Atoi(rest[:len(rest)-1])
			if err != nil {
				return "", fmt.Errorf("invalid relative expiry hours: %s", s)
			}
			return now.UTC().Add(time.Duration(hours) * time.Hour).Format(time.RFC3339), nil
		}
		if d, err := time.ParseDuration(rest); err == nil {
			return now.UTC().Add(d).Format(time.RFC3339), nil
		}
		return "", fmt.Errorf("invalid relative expiry: %s", s)
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format(time.RFC3339), nil
	}
	if _, err := time.Parse("2006-01-02T15:04", s); err == nil {
		return s, nil
	}
	if _, err := time.Parse("2006-01-02", s); err == nil {
		return s, nil
	}
	return "", fmt.Errorf("invalid expires format %q (want YYYY-MM-DD, RFC3339, or +Nd/+Nh)", s)
}

// IsExpired reports whether a known issue's expiry date has passed. Only items
// in StatusKnown expire; items without a parseable date are not expired.
func IsExpired(it *issue.Issue) bool {
	return IsExpiredAt(it, time.Now().UTC())
}

// IsExpiredAt reports whether a known issue's expiry has passed relative to now.
func IsExpiredAt(it *issue.Issue, now time.Time) bool {
	if it == nil || it.Status != StatusKnown {
		return false
	}
	s := strings.TrimSpace(it.Expires)
	if s == "" {
		return false
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Before(now)
	}
	if t, err := time.Parse("2006-01-02T15:04", s); err == nil {
		return t.Before(now.UTC())
	}
	nowUTC := now.UTC()
	today := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.Before(today)
	}
	if len(s) > 10 && (s[10] == ' ' || s[10] == '\t' || s[10] == '(') {
		if t, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return t.Before(today)
		}
	}
	return false
}

// List returns a store's items sorted by PRIORITY then sequence: most urgent
// first (p0 < p1 < p2 < p3 < unset), and within one priority by running number
// ascending (#1, #2, … — oldest first / creation order). Optionally filtered by
// status. The CLI's --reverse flips the whole order.
func List(st *issue.Store, status string) ([]*issue.Issue, error) {
	all, err := st.List()
	if err != nil {
		return nil, err
	}
	out := all
	if status != "" {
		out = out[:0:0]
		for _, it := range all {
			if it.Status == status {
				out = append(out, it)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := PriorityRank(out[i].Priority), PriorityRank(out[j].Priority); ri != rj {
			return ri < rj
		}
		return out[i].Seq < out[j].Seq
	})
	return out, nil
}

// SprintHandles answers the uuid and title of the sprint card numbered seq on
// THIS host's board, or ok=false when no board is linked in or the card does
// not exist. A package-variable seam, not an import: todo does not depend on
// sprint (see issue.Issue.Sprint), so a plain `todo` binary leaves it nil and
// files only the seq; the sprint-aware wiring sets it, and `todo add/edit
// --sprint N` then also writes sprint_id + sprint_title so the story carries
// its sprint to any host that checks the repo out.
var SprintHandles func(seq int64) (uuid, title string, ok bool)

// SprintChanged reconciles the former sprint after a story edit is saved.
// Plain todo binaries leave it nil; sprint-aware binaries retire moved goals.
var SprintChanged func(previous *issue.Issue) error

// StoryClosePreflight runs before SetStatus persists a transition into a closed
// status (done or wontfix), allowing sprint/weave to refuse closure when a
// linked run still holds unpushed unique commits.
var StoryClosePreflight func(st *issue.Store, it *issue.Issue, verb string) error

// StoryClosed runs after SetStatus persists a transition into a closed status,
// releasing claims and tearing down settled run/grade copies for the story.
var StoryClosed func(st *issue.Store, it *issue.Issue, verb string) error

// StorySprintMovePreflight runs before `todo edit --sprint` moves a story off
// its current sprint, refusing if an owned run on that sprint holds unsettled work.
var StorySprintMovePreflight func(st *issue.Store, previous, next *issue.Issue) error

// StorySprintMoved runs after `todo edit --sprint` moves a story off its
// former sprint, reclaiming claims and settled run/grade copies on that sprint.
var StorySprintMoved func(st *issue.Store, previous, current *issue.Issue) error

// SprintPreflight proves the sprint board is writable BEFORE a story edit
// that moves it is saved. A confined manager session (sandbox denies the
// board) must fail here — before any store is written — rather than save
// the story and then fail the board reconcile, which leaves repo cards
// moved while the host index still says missing. Plain todo binaries leave
// it nil (no board, nothing to prove); sprint-aware binaries probe the
// board lock.
var SprintPreflight func() error

// CheckSprintAssignment checks the intended assignee before saving a new
// assignment, including when a preassigned todo moves onto a sprint.
var CheckSprintAssignment func(sprint int64, story, target string) error

// DefaultSprint answers which existing sprint a repository `todo add` joins
// when neither --sprint nor --no-sprint is given. It must fail rather than
// create a card when none exists. Plain todo consumers leave it nil and keep
// the standalone default.
var DefaultSprint func() (int64, error)

// ErrSupervisedSprintRunning lets an implicit add fall back to a standalone todo.
var ErrSupervisedSprintRunning = errors.New("supervised sprint is running and cannot accept new stories. File with `bashy todo add TITLE --no-sprint --parent STORY`. The supervisor plans the next sprint")

// PrepareSprint registers a repository store with an existing selected card
// before writing a linked story. Plain todo hosts leave it nil.
var PrepareSprint func(*issue.Store, int64) error

// LinkSprint sets the story's sprint fields from seq: all three when the seam
// answers, the seq alone when it does not, and none when seq is 0 (unlink).
// The seq is a label scoped to the filer's host; the uuid is the identity.
func LinkSprint(it *issue.Issue, seq int64) {
	it.Sprint, it.SprintID, it.SprintTitle = seq, "", ""
	if seq == 0 || SprintHandles == nil {
		return
	}
	if uuid, title, ok := SprintHandles(seq); ok {
		it.SprintID, it.SprintTitle = uuid, title
	}
}

// CadenceSprint is the cadence of an item whose repetition is driven by a
// SPRINT CYCLE rather than by the clock: `bashy sprint advance` resets it, so
// there is deliberately no due date to advance.
const CadenceSprint = "default"

// ValidateCadence rejects a cadence nothing can interpret.
//
// It exists because an unparseable cadence used to be indistinguishable from
// an on-demand one: Add never checked the string, and SetStatus discarded
// advanceCadence's error, so `--recurring wekly` silently became "repeats, but
// never becomes due". A typo that quietly half-works is worse than one that
// fails, because nothing ever reports it.
func ValidateCadence(cadence string) error {
	c := strings.ToLower(strings.TrimSpace(cadence))
	if c == "" || c == CadenceSprint {
		return nil
	}
	if _, err := advanceCadence(time.Now().UTC(), c); err != nil {
		return fmt.Errorf("%w (want %q for a sprint-driven item, or daily|weekly|monthly, a duration like 24h, or a 5-field cron expression)", err, CadenceSprint)
	}
	return nil
}

func advanceCadence(from time.Time, cadence string) (time.Time, error) {
	c := strings.ToLower(strings.TrimSpace(cadence))
	switch c {
	case "daily":
		return from.AddDate(0, 0, 1), nil
	case "weekly":
		return from.AddDate(0, 0, 7), nil
	case "monthly":
		return from.AddDate(0, 1, 0), nil
	}
	if d, err := time.ParseDuration(cadence); err == nil {
		return from.Add(d), nil
	}
	sched, err := cron.ParseStandard(cadence)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid recurring cadence %q: %w", cadence, err)
	}
	return sched.Next(from), nil
}
