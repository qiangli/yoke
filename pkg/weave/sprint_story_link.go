package weave

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// The sprint↔story link, both directions, keyed on the uuid.
//
// A story's frontmatter carries `sprint: <seq>` (the filer's local number, a
// label), `sprint_id: <uuid>` (the identity) and `sprint_title`. Every host
// runs its own sprint numbers, so once a repo is checked out elsewhere the
// seq may already name an unrelated card there; the uuid never does. Reading
// a sprint's stories therefore matches the uuid first and falls back to the
// seq only for stories filed before the uuid existed (nothing is rewritten on
// read — D13). Writing goes the other way: `todo add/edit --sprint N` asks the
// board, through the seam below, for the uuid and title of card N.

func init() {
	todopkg.CheckSprintAssignment = func(sprint int64, story, target string) error {
		return checkDeliveryMandate(sprint, story, target, "assign")
	}
	todopkg.DefaultSprint = defaultSprintNumber
	todopkg.PrepareSprint = prepareTodoSprint
	todopkg.SprintHandles = sprintHandlesForTodo
	todopkg.SprintPreflight = sprintBoardPreflight
	todopkg.SprintChanged = func(previous *issue.Issue) error {
		if previous.Sprint == 0 && previous.SprintID == "" {
			return nil
		}
		dir, err := sprintStoreDir()
		if err != nil {
			return err
		}
		return withWeaveQueueLock(dir, func(q *weaveQueue) error {
			for _, s := range q.Stories {
				if storyBelongsToSprint(previous, s) {
					sprintRetireMovedGoals(s)
				}
			}
			return nil
		})
	}
	todopkg.StoryClosePreflight = preflightTodoStoryClose
	todopkg.StoryClosed = reclaimOnTodoStoryClose
	todopkg.StorySprintMovePreflight = preflightTodoStorySprintMove
	todopkg.StorySprintMoved = reclaimOnTodoStorySprintMove
}

func resolveStoryRootFromStore(st *issue.Store) string {
	if st == nil || st.Sub != todopkg.RepoSub {
		return ""
	}
	if root, err := normalizeStoryRoot(st.Root); err == nil {
		return root
	}
	return st.Root
}

func lookupSprintForIssue(it *issue.Issue) *weaveStory {
	if it == nil || (it.Sprint == 0 && it.SprintID == "") {
		return nil
	}
	dir, err := sprintStoreDir()
	if err != nil {
		return nil
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return nil
	}
	for _, s := range q.Stories {
		if storyBelongsToSprint(it, s) {
			return s
		}
	}
	return nil
}

func preflightTodoStoryClose(st *issue.Store, it *issue.Issue, verb string) error {
	if it == nil {
		return nil
	}
	s := lookupSprintForIssue(it)
	root := resolveStoryRootFromStore(st)
	if undisposed := storyUndisposedRuns(s, root, it.ID, it.Weave); len(undisposed) > 0 {
		return fmt.Errorf("%s refused for %s — %d linked run(s) still hold unsettled work:\n  %s",
			verb, shortSprintStoryID(it.ID), len(undisposed), strings.Join(undisposed, "\n  "))
	}
	if err := preflightAttachedStoryClaims(s, it.Sprint, it.ID, false); err != nil {
		return fmt.Errorf("%s refused for %s — %w", verb, shortSprintStoryID(it.ID), err)
	}
	return nil
}

func reclaimOnTodoStoryClose(st *issue.Store, it *issue.Issue, verb string) error {
	if it == nil {
		return nil
	}
	s := lookupSprintForIssue(it)
	root := resolveStoryRootFromStore(st)
	_, err := reclaimStoryResources(storyReclaimOptions{
		Sprint:       s,
		SprintID:     it.Sprint,
		SprintUUID:   it.SprintID,
		StoryRoot:    root,
		StoryID:      it.ID,
		StoryWeaveID: it.Weave,
		Actor:        weaveConductorName(""),
		ClosingVerb:  verb,
	})
	return err
}

func preflightTodoStorySprintMove(st *issue.Store, previous, _ *issue.Issue) error {
	if previous == nil || (previous.Sprint == 0 && previous.SprintID == "") {
		return nil
	}
	s := lookupSprintForIssue(previous)
	root := resolveStoryRootFromStore(st)
	if undisposed := storyUndisposedRuns(s, root, previous.ID, previous.Weave); len(undisposed) > 0 {
		return fmt.Errorf("moving story %s off sprint #%d refused — %d linked run(s) still hold unsettled work:\n  %s",
			shortSprintStoryID(previous.ID), previous.Sprint, len(undisposed), strings.Join(undisposed, "\n  "))
	}
	if err := preflightAttachedStoryClaims(s, previous.Sprint, previous.ID, true); err != nil {
		return fmt.Errorf("moving story %s off sprint #%d refused — %w",
			shortSprintStoryID(previous.ID), previous.Sprint, err)
	}
	return nil
}

func reclaimOnTodoStorySprintMove(st *issue.Store, previous, _ *issue.Issue) error {
	if previous == nil || (previous.Sprint == 0 && previous.SprintID == "") {
		return nil
	}
	s := lookupSprintForIssue(previous)
	root := resolveStoryRootFromStore(st)
	_, err := reclaimStoryResources(storyReclaimOptions{
		Sprint:           s,
		SprintID:         previous.Sprint,
		SprintUUID:       previous.SprintID,
		SprintScopedOnly: true,
		StoryRoot:        root,
		StoryID:          previous.ID,
		StoryWeaveID:     previous.Weave,
		Actor:            weaveConductorName(""),
		ClosingVerb:      "todo move-sprint",
	})
	return err
}

// prepareTodoSprint gives all existing cards the same repository registration
// behavior. A missing explicit numeric card retains the normal number-only link.
func prepareTodoSprint(st *issue.Store, seq int64) error {
	dir, err := sprintStoreDir()
	if err != nil {
		return err
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return err
	}
	s := findWeaveStory(q, seq)
	if s == nil {
		return nil
	}
	check := func(s *weaveStory) error {
		if s.Plan != nil && s.Column == "doing" {
			return fmt.Errorf("sprint #%d: %w", seq, todopkg.ErrSupervisedSprintRunning)
		}
		return nil
	}
	if err := check(s); err != nil || st.Sub != todopkg.RepoSub {
		return err
	}
	root, err := normalizeStoryRoot(st.Root)
	if err != nil {
		return err
	}
	for _, have := range s.StoryRoots {
		if sameStoryRoot(have, root) {
			return nil
		}
	}
	return withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, seq)
		if s == nil {
			return fmt.Errorf("selected sprint #%d no longer exists; story left unchanged", seq)
		}
		if err := check(s); err != nil {
			return err
		}
		for _, have := range s.StoryRoots {
			if sameStoryRoot(have, root) {
				return nil
			}
		}
		s.StoryRoots = append(s.StoryRoots, root)
		return nil
	})
}

// sprintBoardPreflight is the pkg/todo preflight seam: it proves THIS host's
// sprint board is writable before a story move is saved anywhere. A conductor
// session confined by its sandbox (the managed-Codex profile that denies
// ~/.bashy while granting the repo) fails HERE, with the story untouched —
// instead of saving the story and then failing the board reconcile, which
// used to leave repo cards moved while the host index still said missing.
//
// The probe proves BOTH halves of the later read-modify-write: taking the
// board lock for an instant (released unmodified), and creating + removing a
// temp file the way the save's tmp+rename needs. Both halves are required:
// a lock file left over from an earlier run opens fine in a directory the
// session may no longer create files in, so the lock alone passes exactly
// when the save then fails. A lock held by another command is contention,
// not denial, and passes — the real reconcile waits its turn as before. The
// probe leaves no board state behind (no queue.json minted, temp removed),
// so a story whose save then fails leaves the board exactly as it was.
func sprintBoardPreflight() error {
	dir, err := sprintStoreDir()
	if err != nil {
		return err
	}
	if err := ensureWeaveQueueDirPath(dir); err != nil {
		return sprintBoardDenied(dir, err)
	}
	l, err := lockfile.TryAcquire(filepath.Join(dir, "queue.lock"), lockfile.Holder{
		Name: "sprint-preflight", PID: os.Getpid(), Intent: "prove board writable", Since: time.Now(),
	})
	if err != nil {
		if errors.Is(err, lockfile.ErrHeld) {
			return nil
		}
		return sprintBoardDenied(dir, err)
	}
	if err := l.Release(); err != nil {
		return sprintBoardDenied(dir, err)
	}
	// The save writes queue.json via a temp file + rename; prove a temp file
	// can be created here before any other store is written.
	f, err := os.CreateTemp(dir, "queue-preflight-*.tmp")
	if err != nil {
		return sprintBoardDenied(dir, err)
	}
	name := f.Name()
	_ = f.Close()
	if err := os.Remove(name); err != nil {
		return sprintBoardDenied(dir, err)
	}
	return nil
}

// sprintBoardDenied turns a raw lock error into the profile fix: a confined
// conductor session needs this directory (plus the repo .git dirs it
// commits) in its writable roots for the whole session.
func sprintBoardDenied(dir string, err error) error {
	return errors.Join(err,
		errors.New("sprint board "+dir+" is not writable: grant it (and the repo .git dirs this session commits) in the session's writable roots, or run the conductor outside the sandbox"))
}

// sprintHandlesForTodo is the pkg/todo seam: uuid + title of the local card
// numbered seq, or ok=false when there is no board or no such card. Never an
// error — a todo files fine with the seq alone.
func sprintHandlesForTodo(seq int64) (string, string, bool) {
	dir, err := sprintStoreDir()
	if err != nil {
		return "", "", false
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return "", "", false
	}
	s := findWeaveStory(q, seq)
	if s == nil || s.UUID == "" {
		return "", "", false
	}
	return s.UUID, s.Title, true
}

// storyBelongsToSprint is THE membership test: the uuid when the story has
// one, the seq otherwise. A story that names a different uuid is not a member
// even when its seq label happens to equal this card's number.
func storyBelongsToSprint(it *issue.Issue, s *weaveStory) bool {
	if it == nil || s == nil {
		return false
	}
	if id := strings.TrimSpace(it.SprintID); id != "" {
		return s.UUID != "" && strings.EqualFold(id, s.UUID)
	}
	return it.Sprint == s.ID
}
