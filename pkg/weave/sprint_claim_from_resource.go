package weave

import (
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/policy/coord"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// A story shows as being worked from the first act that names it (Sprint 938,
// story 561e6c2d): `bashy claim RESOURCE --story SPRINT/STORY` claims the
// story for the caller, the same effect as `bashy sprint claim`, when the
// story is still todo or ready in a running sprint and the caller holds the
// sprint's lease or is the story's assignee. Every other case leaves the board
// as it was: a story another agent holds is never taken over, and the
// resource claim itself succeeds either way.
func init() { coord.StoryClaimed = claimStoryForResource }

func claimStoryForResource(story, holder, resource string) string {
	seq, ref, ok := parseStoryClaimTag(story)
	holder = strings.TrimSpace(holder)
	if !ok || seq <= 0 || holder == "" {
		return ""
	}
	dir, err := sprintStoreDir()
	if err != nil {
		return ""
	}
	var line string
	_ = withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, seq)
		if s == nil || !sprintColumnOpen(s.Column) {
			return nil
		}
		root, it, err := resolveSprintStoryFor(s, "", ref)
		if err != nil || (it.Status != todopkg.StatusTodo && it.Status != todopkg.StatusReady) {
			return nil
		}
		lease, _ := weaveStoryLeaseHeld(s)
		assignee := strings.TrimSpace(it.Assignee)
		if assignee != "" && !strings.EqualFold(assignee, holder) {
			return nil
		}
		if !strings.EqualFold(lease, holder) && !strings.EqualFold(assignee, holder) {
			return nil
		}
		if sprintStoryReadyError("sprint claim", s, root, it, "") != nil {
			return nil
		}
		msg, err := claimSprintStory(s, seq, root, it, holder, false)
		if err != nil {
			line = "claim: story " + shortSprintStoryID(it.ID) + " not claimed on the board: " + err.Error()
			return nil
		}
		weaveStoryAppend(s, holder, "system", fmt.Sprintf("claimed by the resource claim %s taken with --story %s", resource, story))
		line = "claim: " + msg
		return nil
	})
	return line
}
