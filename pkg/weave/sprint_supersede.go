package weave

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/role"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

// Supersede is one recorded action with stated conditions (S914 W4). It
// replaces the free-text `sprint move N done --force` and `todo status ID
// wontfix` that recorded nothing on either side.
//
// When: the water mark or growth trigger was raised (mark), a reaped sprint
// is reviewed as new (reaped), the owner changed goals (goals), a sprint
// outgrew its size or its stories were rewritten (outgrew), two sprints
// overlap (overlap), or a landed feature makes a story irrelevant (landed).
// Otherwise finish the sprint.

var supersedeTriggers = []string{"mark", "reaped", "goals", "outgrew", "overlap", "landed"}

// supersedeSteward is the held steward seat's holder; a var for tests.
var supersedeSteward = stewardSeatHolder

const supersedeHint = "a sprint's manager supersedes its own stories, the steward any sprint on its outpost, the person anything"

func newSprintSupersedeCmd() *cobra.Command {
	var by, trigger, open, reason string
	cmd := &cobra.Command{
		Use:   "supersede <sprint|story> --by <sprint|story> --trigger <" + strings.Join(supersedeTriggers, "|") + ">",
		Short: "Replace a sprint or a story by a named successor, recorded on both",
		Long: "supersede records that a sprint or story is replaced by another, why (--trigger), when and by whom, on both cards.\n" +
			"It refuses while anything in the old item is in progress, and every open story of an old sprint gets a destination:\n" +
			"--open backlog (default: unsprinted), carry (to the replacement, back to todo to be prepared again), or close (needs --reason).\n" +
			"A superseded sprint ends as superseded and is counted apart from delivered work. " + supersedeHint + ".",
		Example: "  bashy sprint supersede 812 --by 820 --trigger overlap --open carry\n  bashy sprint supersede 3c1881cc --by 75e80c44 --trigger landed",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !oneOf(supersedeTriggers, trigger) {
				return fmt.Errorf("--trigger must be one of %s; with none of them the right action is to finish the sprint (bashy sprint end) or the story", strings.Join(supersedeTriggers, "|"))
			}
			if strings.TrimSpace(by) == "" {
				return fmt.Errorf("--by is required: nothing is superseded by nothing; name the replacement sprint or story")
			}
			who, _ := weaveConductorIdentity("")
			if id, err := strconv.ParseInt(args[0], 10, 64); err == nil {
				msg, err := supersedeSprint(id, by, trigger, open, reason, who, time.Now().UTC())
				if err == nil {
					fmt.Fprintln(cmd.OutOrStdout(), msg)
				}
				return err
			}
			msg, err := supersedeStory(args[0], by, trigger, who, time.Now().UTC())
			if err == nil {
				fmt.Fprintln(cmd.OutOrStdout(), msg)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&by, "by", "", "the replacement: a sprint number, or for a story the story (or the landed feature story) that replaces it")
	cmd.Flags().StringVar(&trigger, "trigger", "", "why: "+strings.Join(supersedeTriggers, ", "))
	cmd.Flags().StringVar(&open, "open", "backlog", "where an old sprint's open stories go: backlog, carry or close")
	cmd.Flags().StringVar(&reason, "reason", "", "required with --open close: why the open stories close")
	return cmd
}

func oneOf(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func isPersonCaller(who string) bool {
	_, kind, err := fleetCatalog().ResolvePrincipal(who)
	return err == nil && kind == fleet.KindPerson
}

func sameName(a, b string) bool {
	return strings.TrimSpace(a) != "" && strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func inProgress(status string) bool {
	return status == todopkg.StatusAssigned || status == todopkg.StatusDoing || status == todopkg.StatusSubmitted
}

func sprintStories(s *weaveStory) ([]*issue.Issue, error) {
	var out []*issue.Issue
	for _, root := range sprintDeclaredStoryRoots(s) {
		items, err := todopkg.List(todopkg.RepoStore(root), "")
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if it.Sprint == s.ID {
				out = append(out, it)
			}
		}
	}
	return out, nil
}

func supersedeSprint(id int64, by, trigger, open, reason, who string, now time.Time) (string, error) {
	newID, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(by), "#"), 10, 64)
	if err != nil {
		return "", fmt.Errorf("--by %q: a sprint is superseded by a sprint number", by)
	}
	if !oneOf([]string{"backlog", "carry", "close"}, open) {
		return "", fmt.Errorf("--open must be backlog, carry or close")
	}
	if open == "close" && strings.TrimSpace(reason) == "" {
		return "", fmt.Errorf("--open close needs --reason: no story is closed silently")
	}
	if trigger == "landed" {
		return "", fmt.Errorf("--trigger landed is for a story; a sprint uses mark, reaped, goals, outgrew or overlap")
	}
	// 5. Who may.
	if !sameName(who, supersedeSteward()) && !isPersonCaller(who) {
		return "", fmt.Errorf("%s may not supersede sprint #%d: %s; ask the steward with bashy mb send steward MESSAGE", firstNonEmptyName(who), id, supersedeHint)
	}
	dir, err := sprintStoreDir()
	if err != nil {
		return "", err
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return "", err
	}
	old, repl := findWeaveStory(q, id), findWeaveStory(q, newID)
	// 1. The replacement exists and is named.
	if old == nil {
		return "", fmt.Errorf("sprint #%d not found", id)
	}
	if repl == nil || newID == id {
		return "", fmt.Errorf("replacement sprint #%d does not exist; create it with bashy sprint add, then supersede", newID)
	}
	if old.Column == "done" {
		return "", fmt.Errorf("sprint #%d is already closed", id)
	}
	// 2. Nothing in the old sprint is in progress.
	stories, err := sprintStories(old)
	if err != nil {
		return "", err
	}
	var busy []string
	for _, it := range stories {
		if inProgress(it.Status) {
			busy = append(busy, fmt.Sprintf("story %s is %s", shortSprintStoryID(it.ID), it.Status))
		}
	}
	if old.Lease != nil && old.seat().Live(now) == role.LivenessLive {
		busy = append(busy, "manager "+old.Lease.Holder+" holds a live lease")
	}
	for _, r := range old.Runs {
		if qd, err := weaveQueueDirForSprintRun(r); err == nil {
			if rq, err := loadWeaveQueue(qd); err == nil {
				if it := findWeaveItem(rq, r.ID); it != nil && it.State == "working" {
					busy = append(busy, fmt.Sprintf("run %s#%d is working", r.Repo, r.ID))
				}
			}
		}
	}
	if len(busy) > 0 {
		return "", fmt.Errorf("sprint #%d has work in progress: %s; finish it (bashy sprint accept/reject), yield it (bashy sprint yield), hand off the lease (bashy sprint handoff %d), or let the steward reap it, then supersede",
			id, strings.Join(busy, "; "), id)
	}
	// 3-4. Every open story gets its destination.
	var moved []string
	for _, it := range stories {
		if todopkg.IsClosed(it.Status) {
			continue
		}
		st := todopkg.RepoStore(storyRootOf(old, it))
		switch open {
		case "carry":
			it.Sprint, it.SprintID, it.SprintTitle = repl.ID, repl.UUID, repl.Title
			it.Status, it.PreparedBy, it.Prepared, it.PreparedDigest = todopkg.StatusTodo, "", nil, ""
		case "backlog":
			it.Sprint, it.SprintID, it.SprintTitle = 0, "", ""
		case "close":
			c := now
			it.Status, it.Resolution, it.Closed, it.ClosedBy = todopkg.StatusWontfix, "obsolete", &c, who
			it.Body = wontfixNote(it.Body, who, now, fmt.Sprintf("%s (sprint #%d superseded by #%d, trigger %s)", strings.TrimSpace(reason), id, newID, trigger))
		}
		if _, err := st.Save(it); err != nil {
			return "", fmt.Errorf("story %s: %w; nothing on the sprint cards changed, rerun supersede", it.ID, err)
		}
		moved = append(moved, shortSprintStoryID(it.ID))
	}
	sort.Strings(moved)
	// 6. Recorded both ways; the old sprint ends as superseded.
	err = withWeaveQueueLock(dir, func(q *weaveQueue) error {
		o, n := findWeaveStory(q, id), findWeaveStory(q, newID)
		if o == nil || n == nil {
			return fmt.Errorf("a sprint disappeared during supersede")
		}
		o.SupersededBy = "#" + strconv.FormatInt(newID, 10)
		n.Supersedes = append(n.Supersedes, "#"+strconv.FormatInt(id, 10))
		from := o.Column
		o.Column = "done"
		if sprintColumnOpen(from) {
			_ = closeSprintRoom(o, firstNonEmptyName(who))
		}
		weaveStoryAppend(o, firstNonEmptyName(who), kindStage, fmt.Sprintf("superseded by #%d (trigger %s) by %s; open stories %s: [%s]; ended %s → done as superseded",
			newID, trigger, firstNonEmptyName(who), open, strings.Join(moved, " "), from))
		weaveStoryAppend(n, firstNonEmptyName(who), kindStage, fmt.Sprintf("supersedes #%d (trigger %s) by %s; carried: [%s]",
			id, trigger, firstNonEmptyName(who), strings.Join(carriedOnly(open, moved), " ")))
		return nil
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("sprint #%d superseded by #%d (trigger %s); %d open stor(ies) %s", id, newID, trigger, len(moved), open), nil
}

func carriedOnly(open string, moved []string) []string {
	if open == "carry" {
		return moved
	}
	return nil
}

func firstNonEmptyName(who string) string {
	if strings.TrimSpace(who) == "" {
		return "unknown caller"
	}
	return who
}

// storyRootOf is the declared root that holds the story.
func storyRootOf(s *weaveStory, it *issue.Issue) string {
	for _, root := range sprintDeclaredStoryRoots(s) {
		if got, err := todopkg.ResolveRef(todopkg.RepoStore(root), it.ID); err == nil && got.ID == it.ID {
			return root
		}
	}
	return ""
}

// wontfixNote keeps the reason in the item's notes the way todo status
// wontfix --reason does.
func wontfixNote(body, who string, now time.Time, reason string) string {
	if body != "" && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	return body + fmt.Sprintf("Won't fix (%s, %s): %s\n", firstNonEmptyName(who), now.Format("2006-01-02"), reason)
}

// supersedeStory closes a story as superseded by another story, or by the
// feature story that landed; both bodies say so.
func supersedeStory(ref, by, trigger, who string, now time.Time) (string, error) {
	root, err := normalizeStoryRoot("")
	if err != nil {
		return "", err
	}
	st := todopkg.RepoStore(root)
	old, err := todopkg.ResolveRef(st, ref)
	if err != nil {
		return "", err
	}
	repl, err := todopkg.ResolveRef(st, by)
	if err != nil || repl.ID == old.ID {
		return "", fmt.Errorf("replacement story %q not found in %s: nothing is superseded by nothing", by, root)
	}
	if trigger == "landed" && repl.Status != todopkg.StatusDone {
		return "", fmt.Errorf("--trigger landed needs the feature story that landed; %s is %s, not done", shortSprintStoryID(repl.ID), repl.Status)
	}
	if todopkg.IsClosed(old.Status) {
		return "", fmt.Errorf("story %s is already %s", shortSprintStoryID(old.ID), old.Status)
	}
	if inProgress(old.Status) {
		return "", fmt.Errorf("story %s is %s; finish or yield it first (bashy sprint yield), then supersede", shortSprintStoryID(old.ID), old.Status)
	}
	// Who may: the story's sprint manager, the steward, the person.
	allowed := sameName(who, supersedeSteward()) || isPersonCaller(who)
	if !allowed && old.Sprint != 0 {
		if dir, err := sprintStoreDir(); err == nil {
			if q, err := loadWeaveQueue(dir); err == nil {
				if s := findWeaveStory(q, old.Sprint); s != nil && s.Lease != nil && sameName(s.Lease.Holder, who) {
					allowed = true
				}
			}
		}
	}
	if !allowed {
		return "", fmt.Errorf("%s may not supersede story %s: %s", firstNonEmptyName(who), shortSprintStoryID(old.ID), supersedeHint)
	}
	c := now
	old.Status, old.Resolution, old.Closed, old.ClosedBy = todopkg.StatusWontfix, "obsolete", &c, who
	old.Body = wontfixNote(old.Body, who, now, fmt.Sprintf("superseded by %s (trigger %s)", shortSprintStoryID(repl.ID), trigger))
	repl.Body = strings.TrimRight(repl.Body, "\n") + fmt.Sprintf("\n\nSupersedes %s (%s).\n", shortSprintStoryID(old.ID), now.Format(time.RFC3339))
	if _, err := st.Save(old); err != nil {
		return "", err
	}
	if _, err := st.Save(repl); err != nil {
		return "", err
	}
	return fmt.Sprintf("story %s superseded by %s (trigger %s)", shortSprintStoryID(old.ID), shortSprintStoryID(repl.ID), trigger), nil
}
