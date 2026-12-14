package weave

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/sprintplan"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

type planStory struct {
	ID          string      `json:"id"`
	Depends     []string    `json:"depends,omitempty"`
	Resources   []string    `json:"resources,omitempty"`
	Measurement DurationRow `json:"measurement"`
}

type sprintSchedule struct {
	Sprint         int64             `json:"sprint"`
	Agents         int               `json:"agents"`
	History        string            `json:"history"`
	Capacity       map[string]int    `json:"capacity"`
	CapacitySource map[string]string `json:"capacity_source"`
	Stories        []planStory       `json:"stories"`
	Missing        int               `json:"missing_history"`
	Plan           *sprintplan.Plan  `json:"p50,omitempty"`
	Risk           *sprintplan.Plan  `json:"p90,omitempty"`
}

func newSprintPlanCmd() *cobra.Command {
	var schedule, replay, asJSON bool
	var agents int
	var pools map[string]int
	cmd := &cobra.Command{
		Use: "plan N --schedule", Short: "Schedule sprint stories using measured claim-to-submit times",
		Long: "Plan all stories using matching kind, repo and story points. The default uses history before this sprint. Missing samples leave the schedule untimed. Set dependencies and exclusive resources with todo edit --depends and --resources. Use --capacity for multi-slot pools.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !schedule {
				return fmt.Errorf("sprint plan: specify --schedule")
			}
			if agents < 1 {
				return fmt.Errorf("--agents must be positive")
			}
			id, err := sprintArg(cmd, (&weaveOutputFlags{}).mode(), "sprint plan", args[0])
			if err != nil {
				return err
			}
			dir, err := sprintStoreDir()
			if err != nil {
				return err
			}
			q, err := loadWeaveQueue(dir)
			if err != nil {
				return err
			}
			s := findWeaveStory(q, id)
			if s == nil {
				return fmt.Errorf("sprint #%d not found", id)
			}
			cutoff := id
			if replay {
				cutoff = 0
			}
			samples, dropped, err := ReadDurations(cutoff)
			if err != nil {
				return err
			}
			report, err := buildSprintSchedule(s, samples, agents, pools)
			if err != nil {
				return err
			}
			report.History = "claim to submission before sprint start"
			if replay {
				report.History = "replay using all available claim-to-submit history (includes target sprint)"
			}
			if dropped > 0 {
				report.History += fmt.Sprintf(" (dropped %d story intervals under 60s)", dropped)
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
			}
			report.print(cmd.OutOrStdout())
			return nil
		}}
	f := cmd.Flags()
	f.BoolVar(&schedule, "schedule", false, "compute critical path, bounds and parallel schedule")
	f.BoolVar(&asJSON, "json", false, "emit JSON")
	f.BoolVar(&replay, "replay", false, "include the target sprint and later data for retrospective analysis")
	f.IntVar(&agents, "agents", 1, "available agent count")
	f.StringToIntVar(&pools, "capacity", nil, "pool slots, e.g. qa=2 (otherwise one exclusive claim)")
	return cmd
}

func buildSprintSchedule(s *weaveStory, samples []DurationSample, agents int, pools map[string]int) (sprintSchedule, error) {
	r := sprintSchedule{Sprint: s.ID, Agents: agents, Capacity: map[string]int{}, CapacitySource: map[string]string{}}
	catalog := fleet.New()
	for _, root := range sprintStoryRoots(s) {
		items, err := todopkg.List(todopkg.RepoStore(root), "")
		if err != nil {
			return r, err
		}
		for _, it := range items {
			if !storyBelongsToSprint(it, s) {
				continue
			}
			row := planStory{ID: it.ID, Depends: it.Depends, Measurement: LookupDuration(samples, durationStoryKey(s, root, it))}
			for _, name := range it.Resources {
				if rec, ok := catalog.Resource(name); ok {
					name = rec.Name
				}
				row.Resources = append(row.Resources, name)
				r.Capacity[name] = 1
				r.CapacitySource[name] = "exclusive claim"
			}
			r.Stories = append(r.Stories, row)
		}
	}
	if len(r.Stories) == 0 {
		return r, fmt.Errorf("no stories found for sprint #%d", s.ID)
	}
	for name, n := range pools {
		if n < 1 || r.Capacity[name] == 0 {
			return r, fmt.Errorf("--capacity needs a used resource name and positive count, got %s=%d", name, n)
		}
		r.Capacity[name] = n
		r.CapacitySource[name] = "--capacity"
	}
	sort.Slice(r.Stories, func(i, j int) bool { return r.Stories[i].ID < r.Stories[j].ID })
	err := r.compute()
	return r, err
}

func (r *sprintSchedule) compute() error {
	tasks := make([]sprintplan.Task, len(r.Stories))
	for i, row := range r.Stories {
		if row.Measurement.Runs == 0 {
			r.Missing++
		}
		tasks[i] = sprintplan.Task{ID: row.ID, Depends: row.Depends, Resources: row.Resources, Duration: time.Duration(row.Measurement.P50MS) * time.Millisecond}
	}
	if r.Missing > 0 {
		return sprintplan.Validate(tasks, r.Capacity)
	}
	plan, err := sprintplan.Build(tasks, r.Agents, r.Capacity)
	if err != nil {
		return err
	}
	for i, row := range r.Stories {
		tasks[i].Duration = time.Duration(row.Measurement.P90MS) * time.Millisecond
	}
	risk, err := sprintplan.Build(tasks, r.Agents, r.Capacity)
	if err != nil {
		return err
	}
	r.Plan, r.Risk = &plan, &risk
	return nil
}

func (r sprintSchedule) print(w io.Writer) {
	if r.Missing > 0 {
		fmt.Fprintf(w, "no history for %d/%d stories, cannot time the full schedule\n", r.Missing, len(r.Stories))
	}
	fmt.Fprintf(w, "Sprint %d · %s · agents %d (plan input)\n", r.Sprint, r.History, r.Agents)
	for _, name := range slices.Sorted(maps.Keys(r.Capacity)) {
		fmt.Fprintf(w, "  %s capacity %d (%s)\n", name, r.Capacity[name], r.CapacitySource[name])
	}
	for _, row := range r.Stories {
		m := row.Measurement
		fmt.Fprintf(w, "%s %s ", row.ID, planKey(m.Key))
		if m.Runs == 0 {
			fmt.Fprintf(w, "no history, closest: %s\n", planKey(m.Closest))
			continue
		}
		fmt.Fprintf(w, "runs %d p50 %v p90 %v\n", m.Runs, time.Duration(m.P50MS)*time.Millisecond, time.Duration(m.P90MS)*time.Millisecond)
	}
	p := r.Plan
	if p == nil {
		return
	}
	resource := p.BusiestResource
	if resource == "" {
		resource = "(none declared)"
	}
	fmt.Fprintf(w, "p50 critical path %s (%v) · work %v · lower bound %v = max(span %v, work/agents %v, resource %s %v)\n", strings.Join(p.CriticalPath, " → "), p.Span, p.Work, p.LowerBound, p.Span, p.AgentBound, resource, p.ResourceBound)
	fmt.Fprintf(w, "useful agents %d (peak with no agent limit) · makespan %v · risk scenario with p90 inputs %v\n", p.UsefulAgents, p.Makespan, r.Risk.Makespan)
	for _, slot := range p.Slots {
		fmt.Fprintf(w, "%s agent %d %v – %v\n", slot.ID, slot.Agent, slot.Start, slot.End)
	}
}

func planKey(key map[string]string) string {
	var fields []string
	for _, name := range slices.Sorted(maps.Keys(key)) {
		fields = append(fields, name+"="+key[name])
	}
	if len(fields) == 0 {
		return "none"
	}
	return strings.Join(fields, ",")
}
