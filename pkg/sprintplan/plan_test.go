package sprintplan

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMeasuredSchedule(t *testing.T) {
	const m = time.Minute
	tasks := []Task{
		{ID: "c", Duration: 4 * m, Resources: []string{"gate"}},
		{ID: "a", Duration: 3 * m, Resources: []string{"gate"}},
		{ID: "b", Duration: 5 * m, Depends: []string{"a"}, Resources: []string{"gate", "qa"}},
		{ID: "d", Duration: 2 * m, Depends: []string{"c", "b"}},
		{ID: "e", Duration: 6 * m, Resources: []string{"qa"}},
	}
	for _, tc := range []struct {
		agents, gate, useful int
		bound, end           time.Duration
	}{
		{1, 1, 2, 20 * m, 20 * m},
		{3, 1, 2, 12 * m, 14 * m},
		{4, 2, 3, 11 * m, 13 * m},
	} {
		caps := map[string]int{"gate": tc.gate, "qa": 1}
		p, err := Build(tasks, tc.agents, caps)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(p.CriticalPath, []string{"a", "b", "d"}) || p.Span != 10*m || p.Work != 20*m || p.LowerBound != tc.bound || p.Makespan != tc.end || p.UsefulAgents != tc.useful {
			t.Errorf("agents=%d gate=%d: %+v", tc.agents, tc.gate, p)
		}
		checkSchedule(t, tasks, tc.agents, caps, p)
	}
}

func checkSchedule(t *testing.T, tasks []Task, agents int, caps map[string]int, p Plan) {
	t.Helper()
	byID := map[string]Task{}
	for _, task := range tasks {
		byID[task.ID] = task
	}
	seen := map[string]Slot{}
	for _, s := range p.Slots {
		task, ok := byID[s.ID]
		if _, dup := seen[s.ID]; !ok || dup || s.End-s.Start != task.Duration || s.Start < 0 || s.End > p.Makespan || s.Agent < 1 || s.Agent > agents {
			t.Fatalf("invalid slot %+v", s)
		}
		for _, dep := range task.Depends {
			if prev, ok := seen[dep]; !ok || prev.End > s.Start {
				t.Fatalf("broken dependency %s on %s", s.ID, dep)
			}
		}
		seen[s.ID] = s
		used := map[string]int{}
		for id, prev := range seen {
			if prev.End <= s.Start {
				continue
			}
			if id != s.ID && prev.Agent == s.Agent {
				t.Fatalf("double-booked agent %d", s.Agent)
			}
			for _, r := range byID[id].Resources {
				used[r]++
				if used[r] > caps[r] {
					t.Fatalf("overbooked %s", r)
				}
			}
		}
	}
	if len(seen) != len(tasks) {
		t.Fatalf("incomplete plan: %+v", p)
	}
}

func TestInvalidSchedule(t *testing.T) {
	for _, tt := range []struct {
		tasks []Task
		want  string
	}{
		{[]Task{{ID: "a", Depends: []string{"b"}}, {ID: "b", Depends: []string{"a"}}}, "cycle"},
		{[]Task{{ID: "a", Depends: []string{"gone"}}}, "gone"},
		{[]Task{{ID: "a", Resources: []string{"qa"}}}, "capacity"},
		{[]Task{{ID: "a"}, {ID: "a"}}, "duplicate"},
		{[]Task{{ID: "a"}}, "no history"},
	} {
		_, err := Build(tt.tasks, 2, nil)
		if err == nil || !strings.Contains(err.Error(), tt.want) || (tt.want == "cycle" && !strings.Contains(err.Error(), "--depends")) {
			t.Errorf("want %s, got %v", tt.want, err)
		}
	}
}

// A three-way tie with two lanes exercises both capacity normalization
// (ceil(3/2)) and deterministic ID ordering irrespective of input order.
func TestScheduleTies(t *testing.T) {
	tasks := []Task{
		{ID: "z", Duration: 1, Resources: []string{"gate"}},
		{ID: "a", Duration: 1, Resources: []string{"gate"}},
		{ID: "b", Duration: 1, Resources: []string{"gate"}},
	}
	for range 2 {
		p, err := Build(tasks, 4, map[string]int{"gate": 2})
		if err != nil {
			t.Fatal(err)
		}
		want := []Slot{{"a", 1, 0, 1}, {"b", 2, 0, 1}, {"z", 1, 1, 2}}
		if !slices.Equal(p.Slots, want) || p.ResourceBound != 2 || p.BusiestResource != "gate" || p.UsefulAgents != 2 {
			t.Fatalf("plan %+v", p)
		}
		slices.Reverse(tasks)
	}
}
