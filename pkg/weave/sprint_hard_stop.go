package weave

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

func (s *weaveStory) budgetSpent(now time.Time) bool {
	return s.Plan != nil && s.Plan.Max != "" && s.Plan.DeadlineMS > 0 && now.UnixMilli() >= s.Plan.DeadlineMS
}

// Keep test identifiers, never raw gate output, in a public todo.
var failedTest = regexp.MustCompile(`(?m)^\s*--- FAIL: ([A-Za-z0-9_./-]+)`)

func budgetFailures(output string) []string {
	var names []string
	for _, m := range failedTest.FindAllStringSubmatch(output, -1) {
		if !slices.Contains(names, m[1]) {
			names = append(names, m[1])
		}
	}
	if len(names) == 0 {
		return []string{"build or test gate"}
	}
	return names
}

// The driver supplies the same gate-host wrapper used for acceptance. The
// normal end command still owns the clean-tree and lifecycle checks.
func newSprintBudgetReturnCmd() *cobra.Command {
	var gate string
	var flags weaveOutputFlags
	cmd := &cobra.Command{Use: "budget-return N", Hidden: true, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		id, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			return err
		}
		s, err := sprintOwnerSnapshot(id)
		if err != nil {
			return err
		}
		if err = requireSprintManager(s); err != nil {
			return err
		}
		if !s.budgetSpent(time.Now()) || s.Reviewer == "" || gate == "" {
			return fmt.Errorf("expired supervised sprint and gate required; run bashy sprint drive %d --test-runner RUNNER --acceptance-cmd CHECKS", id)
		}
		if s.Plan.ReturnNote != "" {
			return nil
		}
		if len(sprintUndisposedRuns(s)) > 0 {
			return fmt.Errorf("sprint #%d has unsettled runs; inspect bashy sprint prune %d and finish or yield them before retrying", id, id)
		}
		root, err := os.Getwd()
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 45*time.Minute)
		defer cancel()
		result := runDrainGate(ctx, root, gate)
		if !result.Ran || ctx.Err() != nil || result.ExitCode < 0 || result.ExitCode == 126 || result.ExitCode == 127 || result.ExitCode == 255 {
			return fmt.Errorf("gate host did not complete checks; retry bashy sprint drive %d --test-runner RUNNER --acceptance-cmd CHECKS", id)
		}
		return runWeaveStoryMutate(cmd, id, "sprint budget-return", &flags, func(current *weaveStory) (string, error) {
			if err := requireSprintManager(current); err != nil {
				return "", err
			}
			if current.UUID != s.UUID || !current.budgetSpent(time.Now()) || len(sprintUndisposedRuns(current)) != 0 {
				return "", fmt.Errorf("sprint changed during checks; inspect bashy sprint show %d", id)
			}
			if current.Plan.ReturnNote != "" {
				return "", nil
			}
			now := time.Now()
			note, err := returnBudgetStories(current, root, now, result)
			if err != nil {
				return "", err
			}
			current.Plan.ReturnNote = note
			weaveStoryAppend(current, weaveStoryConductorName(current, ""), "decision", note)
			return note, nil
		})
	}}
	cmd.Flags().StringVar(&gate, "gate", "", "routed build and test command")
	return cmd
}

func returnBudgetStories(s *weaveStory, root string, now time.Time, result drainGateOutcome) (string, error) {
	stories, err := loadSprintStories(s)
	if err != nil {
		return "", err
	}
	var returned, findings []string
	if !result.Passed {
		st := todopkg.RepoStore(root)
		rows, err := st.List()
		if err != nil {
			return "", err
		}
		parent := "sprint:" + s.UUID
		for _, name := range budgetFailures(result.Output) {
			title := fmt.Sprintf("Sprint #%d hard stop: %s failed", s.ID, name)
			var ref string
			for _, r := range rows {
				if r.Parent == parent && r.Title == title {
					ref = r.ID
					break
				}
			}
			if ref == "" {
				it, err := todopkg.AddWith(st, title, "Reproduce on the gate host with the sprint's preflight checks.", "p1", nil, "", "", func(it *issue.Issue) { it.Kind = issue.KindBug; it.Parent = parent; it.Depth = 1 })
				if err != nil {
					return "", err
				}
				ref = it.ID
			}
			s.Plan.Returned = append(s.Plan.Returned, sprintStoryRef{Repo: root, ID: ref})
			findings = append(findings, ref)
		}
	}
	for _, story := range stories {
		if todopkg.IsClosed(story.Status) {
			continue
		}
		st := todopkg.RepoStore(story.Ref.Repo)
		it, err := st.Resolve(story.Ref.ID)
		if err != nil {
			return "", err
		}
		if todopkg.IsClosed(it.Status) || !storyBelongsToSprint(it, s) {
			continue
		}
		if it.Assignee != "" {
			if err := releaseStoryClaim(s.ID, it.ID, it.Assignee); err != nil {
				return "", err
			}
		}
		it.Status, it.Assignee = todopkg.StatusTodo, ""
		it.Submitted, it.SubmittedBy = nil, ""
		it.Prepared, it.PreparedBy, it.PreparedDigest = nil, "", ""
		todopkg.LinkSprint(it, 0)
		if _, err := st.Save(it); err != nil {
			return "", err
		}
		s.Plan.Returned = append(s.Plan.Returned, story.Ref)
		returned = append(returned, it.ID)
	}
	return fmt.Sprintf("Sprint #%d hard stop: planned %s, actual %s. Returned [%s]. Gate passed %t. Findings [%s].", s.ID, s.Plan.Max, now.Sub(s.Plan.Started).Round(time.Second), strings.Join(returned, ", "), result.Passed, strings.Join(findings, ", ")), nil
}
