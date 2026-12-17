package weave

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func sprintOrientationError(s *weaveStory) error {
	goalMissing := s == nil || strings.TrimSpace(s.PrimaryGoal) == ""
	specMissing := s == nil || strings.TrimSpace(s.SpecRef) == ""
	switch {
	case goalMissing && specMissing:
		return fmt.Errorf("sprint requires a primary goal and master execution plan before take/start — set --primary-goal and --spec with `bashy sprint edit`")
	case goalMissing:
		return fmt.Errorf("sprint requires a primary goal before take/start — set --primary-goal with `bashy sprint edit`")
	case specMissing:
		return fmt.Errorf("sprint requires a master execution plan before take/start — set --spec with `bashy sprint edit`")
	default:
		return nil
	}
}

func sprintOrientationLine(s *weaveStory) string {
	line := fmt.Sprintf("primary goal: %s\nmaster plan: %s", strings.TrimSpace(s.PrimaryGoal), strings.TrimSpace(s.SpecRef))
	if s != nil && len(s.Directives) > 0 {
		line += "\n" + formatSprintDirectivesSection(s.ID, s.Directives)
	}
	return line
}

// The dispatch gate is opt-in. By default a story is dispatched whether or
// not it was prepared, and the prepare record is shown as information. On a
// sprint with a "require:prepared" directive a story is handed to a worker
// only once it is ready — prepared against what exists, triaged, sized and
// briefed, with a record of who did it. Stories already in someone's hands,
// waiting on review, blocked or closed pass. A recorded override with a
// reason passes too, and removing the directive turns the gate off.

const unpreparedFlag = "unprepared"

func attachUnpreparedOverride(cmd *cobra.Command, reason *string) {
	cmd.Flags().StringVar(reason, unpreparedFlag, "", "on a sprint that requires prepared stories (directive rule require:prepared), dispatch one that is not ready; the reason is recorded on the card")
}

// sprintStoryReadyError refuses one story that is not ready on a sprint that
// requires prepared stories, naming it and the command that prepares it. A
// non-empty override passes.
func sprintStoryReadyError(verb string, s *weaveStory, root string, it *issue.Issue, override string) error {
	if _, on := sprintRequirement(s, sprintCheckPrepared); !on {
		return nil
	}
	if it == nil || !todopkg.Unprepared(it) || strings.TrimSpace(override) != "" {
		return nil
	}
	why := "is " + it.Status
	if todopkg.ReadyStale(it) {
		why = "was ready but its text changed after it was prepared"
	}
	return fmt.Errorf("%s: story %s (%s) %s, and sprint #%d requires prepared stories — prepare it first: `%s` (records who, when and a digest of its text); to dispatch it anyway, pass --%s \"<reason>\", which is recorded on the card; to stop requiring it on this sprint: `%s`",
		verb, shortSprintStoryID(it.ID), it.Title, why, s.ID, todopkg.PrepareCommand(it.ID, root), unpreparedFlag, sprintRequirementOff(s, sprintCheckPrepared))
}

// sprintUnpreparedError refuses taking, starting or handing off a sprint
// that requires prepared stories while any of its open stories still waits
// to be prepared. A non-empty override passes.
func sprintUnpreparedError(verb string, s *weaveStory, override string) error {
	if s == nil || strings.TrimSpace(override) != "" {
		return nil
	}
	if _, on := sprintRequirement(s, sprintCheckPrepared); !on {
		return nil
	}
	stories, err := loadSprintStories(s)
	if err != nil {
		return fmt.Errorf("%s: cannot check that sprint #%d's stories are ready: %w — repair the store, or pass --%s \"<reason>\" to proceed, recorded on the card", verb, s.ID, err, unpreparedFlag)
	}
	var lines []string
	for _, st := range stories {
		if st.Unprepared {
			lines = append(lines, fmt.Sprintf("  %s [%s] %s — `%s`", shortSprintStoryID(st.Ref.ID), st.Status, st.Title, todopkg.PrepareCommand(st.Ref.ID, st.Ref.Repo)))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return fmt.Errorf("%s: sprint #%d requires prepared stories and has %d not ready to dispatch — prepare each (records who, when and a digest of its text):\n%s\nor pass --%s \"<reason>\" to proceed, recorded on the card as an override; to stop requiring it on this sprint: `%s`",
		verb, s.ID, len(lines), strings.Join(lines, "\n"), unpreparedFlag, sprintRequirementOff(s, sprintCheckPrepared))
}

// recordUnpreparedOverride writes the override to the card, where the
// steward's and assistant's reports count it.
func recordUnpreparedOverride(s *weaveStory, who, verb, subject, reason string) {
	if s == nil || strings.TrimSpace(reason) == "" {
		return
	}
	weaveStoryAppend(s, who, "decision", fmt.Sprintf("unprepared override at %s (%s): %s", verb, subject, strings.TrimSpace(reason)))
}

// sprintDispatchReadyError is the gate for a seat-moving verb: with a story
// named it checks that story, otherwise every open story of the sprint.
func sprintDispatchReadyError(verb string, s *weaveStory, story, override string) error {
	if _, on := sprintRequirement(s, sprintCheckPrepared); !on {
		return nil
	}
	if strings.TrimSpace(story) == "" {
		return sprintUnpreparedError(verb, s, override)
	}
	root, it, err := resolveSprintStoryFor(s, "", story)
	if err != nil {
		return err
	}
	return sprintStoryReadyError(verb, s, root, it, override)
}

// recordUnpreparedOverrideOn records the override for a verb that does not
// already hold the card's lock (sprint assign).
func recordUnpreparedOverrideOn(id int64, who, verb, subject, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return nil
	}
	dir, err := sprintStoreDir()
	if err != nil {
		return err
	}
	return withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, id)
		if s == nil {
			return fmt.Errorf("sprint #%d not found", id)
		}
		recordUnpreparedOverride(s, who, verb, subject, reason)
		return nil
	})
}
