package weave

import (
	"errors"
	"strings"

	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// ClaimOfferedStory uses the authenticated remote account in place of a
// local fleet registration. Recheck membership and assignment inside the same
// queue lock used by local claims, without a force or preparation override.
func ClaimOfferedStory(id int64, repo, story, actor string) error {
	dir, err := sprintStoreDir()
	if err != nil {
		return err
	}
	return withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, id)
		if s == nil || !sprintColumnOpen(s.Column) || strings.TrimSpace(actor) == "" || repo == "" {
			return errors.New("inactive sprint or missing caller. Check bashy offer list")
		}
		root, it, err := resolveSprintStoryFor(s, repo, story)
		if err != nil || it.ID != story || todopkg.IsClosed(it.Status) || it.Status == todopkg.StatusSubmitted || it.Assignee != "" && it.Assignee != actor {
			return errors.New("story unavailable. Check bashy offer list")
		}
		if err := sprintStoryReadyError("sprint claim", s, root, it, ""); err != nil {
			return err
		}
		_, err = claimSprintStory(s, id, root, it, actor, false)
		return err
	})
}
