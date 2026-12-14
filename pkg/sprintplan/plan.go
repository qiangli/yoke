// Package sprintplan schedules measured, non-preemptive stories. A story
// occupies one agent and one unit of every listed resource until completion.
package sprintplan

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"time"
)

type Task struct {
	ID                 string
	Depends, Resources []string
	Duration           time.Duration
}

type Slot struct {
	ID    string        `json:"id"`
	Agent int           `json:"agent"`
	Start time.Duration `json:"start_ns"`
	End   time.Duration `json:"end_ns"`
}

type Plan struct {
	CriticalPath    []string      `json:"critical_path"`
	Span            time.Duration `json:"span_ns"`
	Work            time.Duration `json:"work_ns"`
	AgentBound      time.Duration `json:"agent_bound_ns"`
	ResourceBound   time.Duration `json:"resource_bound_ns"`
	BusiestResource string        `json:"busiest_resource,omitempty"`
	LowerBound      time.Duration `json:"lower_bound_ns"`
	Makespan        time.Duration `json:"makespan_ns"`
	UsefulAgents    int           `json:"useful_agents"`
	Slots           []Slot        `json:"slots"`
}

// Validate checks the graph even if some stories don't have history yet.
func Validate(tasks []Task, capacity map[string]int) error {
	_, err := ordered(tasks, capacity)
	return err
}

// ordered returns a topological order with predecessors first.
func ordered(tasks []Task, capacity map[string]int) ([]Task, error) {
	index := make(map[string]Task, len(tasks))
	for _, t := range tasks {
		if t.ID == "" {
			return nil, fmt.Errorf("empty story ID")
		}
		if _, exists := index[t.ID]; exists {
			return nil, fmt.Errorf("duplicate story %s", t.ID)
		}
		index[t.ID] = t
		seen := map[string]bool{}
		for _, r := range t.Resources {
			if r == "" || capacity[r] < 1 {
				return nil, fmt.Errorf("story %s needs positive capacity for resource %q", t.ID, r)
			}
			if seen[r] {
				return nil, fmt.Errorf("story %s lists duplicate resource %q", t.ID, r)
			}
			seen[r] = true
		}
	}
	order := make([]Task, 0, len(tasks))
	visiting, done := map[string]bool{}, map[string]bool{}
	var visit func(Task) error
	visit = func(t Task) error {
		if done[t.ID] {
			return nil
		}
		visiting[t.ID] = true
		for _, id := range t.Depends {
			dep, ok := index[id]
			if !ok {
				return fmt.Errorf("story %s depends on missing story %s; correct it with bashy todo edit %s --depends ID,...", t.ID, id, t.ID)
			}
			if visiting[id] {
				return fmt.Errorf("dependency cycle through %s and %s; remove %s with bashy todo edit %s --depends ID,... (empty clears)", t.ID, id, id, t.ID)
			}
			if err := visit(dep); err != nil {
				return err
			}
		}
		delete(visiting, t.ID)
		done[t.ID] = true
		order = append(order, t)
		return nil
	}
	for _, t := range tasks {
		if err := visit(t); err != nil {
			return nil, err
		}
	}
	return order, nil
}

func divide(d time.Duration, n int) time.Duration {
	// Round a positive lower bound up to the next whole nanosecond.
	return 1 + (d-1)/time.Duration(n)
}

// Build prioritizes ready tasks by the longest chain remaining through
// each task. The schedule is feasible, not necessarily optimal.
func Build(tasks []Task, agents int, capacity map[string]int) (Plan, error) {
	if agents < 1 {
		return Plan{}, fmt.Errorf("--agents must be positive")
	}
	order, err := ordered(tasks, capacity)
	if err != nil {
		return Plan{}, err
	}
	var p Plan
	load := map[string]time.Duration{}
	for _, t := range order {
		if t.Duration <= 0 {
			return Plan{}, fmt.Errorf("story %s: no history", t.ID)
		}
		if t.Duration > math.MaxInt64-p.Work {
			return Plan{}, fmt.Errorf("total measured work exceeds duration range")
		}
		p.Work += t.Duration
		for _, r := range t.Resources {
			load[r] += t.Duration
		}
	}
	if len(order) == 0 {
		return p, nil
	}
	p.AgentBound = divide(p.Work, agents)
	for r, d := range load {
		bound := divide(d, capacity[r])
		if bound > p.ResourceBound || bound == p.ResourceBound && r < p.BusiestResource {
			p.ResourceBound, p.BusiestResource = bound, r
		}
	}

	// Walk backward to compute each story's rank and one critical successor.
	rank := map[string]time.Duration{}
	next := map[string]string{}
	for _, t := range slices.Backward(order) {
		rank[t.ID] += t.Duration
		for _, id := range t.Depends {
			if rank[t.ID] > rank[id] || rank[t.ID] == rank[id] && t.ID < next[id] {
				rank[id], next[id] = rank[t.ID], t.ID
			}
		}
	}
	slices.SortFunc(order, func(a, b Task) int {
		return cmp.Or(cmp.Compare(rank[b.ID], rank[a.ID]), cmp.Compare(a.ID, b.ID))
	})
	for id := order[0].ID; id != ""; id = next[id] {
		p.CriticalPath = append(p.CriticalPath, id)
	}
	p.Span = rank[order[0].ID]
	p.LowerBound = max(p.Span, p.AgentBound, p.ResourceBound)
	// One uncapped pass gives a sufficient lane count under resource limits.
	p.Slots, p.Makespan, p.UsefulAgents = simulate(order, len(order), capacity)
	if agents < p.UsefulAgents {
		p.Slots, p.Makespan, _ = simulate(order, agents, capacity)
	}
	return p, nil
}

// simulate advances only at completions. Release all finishing tasks before
// assigning any ready work at the same timestamp.
func simulate(order []Task, agents int, capacity map[string]int) ([]Slot, time.Duration, int) {
	var now, makespan time.Duration
	slots := make([]Slot, 0, len(order))
	running := map[int]Task{}
	ends := map[string]time.Duration{}
	used := map[string]int{}
	peak := 0
	for len(slots) < len(order) {
		for lane, t := range running {
			if ends[t.ID] == now {
				for _, r := range t.Resources {
					used[r]--
				}
				delete(running, lane)
			}
		}
		lane := 1
	candidates:
		for _, t := range order {
			if len(running) == agents {
				break
			}
			if _, started := ends[t.ID]; started {
				continue
			}
			for _, id := range t.Depends {
				if end, started := ends[id]; !started || end > now {
					continue candidates
				}
			}
			for _, r := range t.Resources {
				if used[r] >= capacity[r] {
					continue candidates
				}
			}
			for running[lane].ID != "" {
				lane++
			}
			running[lane] = t
			for _, r := range t.Resources {
				used[r]++
			}
			ends[t.ID] = now + t.Duration
			makespan = max(makespan, ends[t.ID])
			slots = append(slots, Slot{ID: t.ID, Agent: lane, Start: now, End: ends[t.ID]})
		}
		peak = max(peak, len(running))
		now = math.MaxInt64
		for _, t := range running {
			now = min(now, ends[t.ID])
		}
	}
	return slots, makespan, peak
}
