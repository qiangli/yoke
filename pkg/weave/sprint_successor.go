package weave

import (
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// The default is the host's durable work queue, not the retiring conductor.
// Validate before reclaiming workers or claims. Repeating end preserves a
// previously recorded destination unless another was explicitly requested.
func sprintEndSuccessor(s *weaveStory, name string, explicit bool) (string, error) {
	if !explicit {
		if s.Column == "done" && s.Successor != "" {
			return s.Successor, nil
		}
		name = todopkg.DefaultOwner
	} else {
		agent, ok := canonicalFleetAgentName(name)
		if !ok {
			return "", fmt.Errorf("unknown --successor %q; choose an agent from `bashy agent list` and retry with --successor NAME", name)
		}
		name = agent
	}
	if strings.EqualFold(name, s.Owner) {
		return "", fmt.Errorf("successor %q is the retiring seat; choose a different agent from `bashy agent list` with --successor NAME", name)
	}
	return name, nil
}

// Only explicitly listed follow-ups may change owners. Open sprint stories
// remain a hard closure failure. Validate the whole list before any writes.
func assignSprintFollowUps(s *weaveStory, successor string, refs []string) ([]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	root, err := normalizeStoryRoot("")
	if err != nil {
		return nil, err
	}
	store := todopkg.RepoStore(root)
	var pending []*issue.Issue
	var ids []string
	for _, ref := range refs {
		it, err := todopkg.ResolveRef(store, ref)
		if err != nil {
			return nil, fmt.Errorf("--follow-up %q: %w; choose a task from `bashy todo list`", ref, err)
		}
		if !todopkg.IsOpen(it.Status) {
			continue
		}
		if storyBelongsToSprint(it, s) {
			return nil, fmt.Errorf("close or move story %s before ending sprint #%d", it.ID, s.ID)
		}
		if held := it.Assignee; held != "" && held != s.Owner && held != successor {
			return nil, fmt.Errorf("follow-up %s belongs to %s; coordinate with them or omit --follow-up %s", it.ID, held, it.ID)
		}
		ids = append(ids, it.ID)
		if it.Assignee != successor {
			pending = append(pending, it)
		}
	}
	for _, it := range pending {
		it.Assignee = successor
		if _, err := store.Save(it); err != nil {
			return nil, fmt.Errorf("assign follow-up %s to %s: %w", it.ID, successor, err)
		}
	}
	return ids, nil
}
