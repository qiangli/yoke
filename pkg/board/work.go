package board

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/todo"
)

type workRoute struct {
	supervisor, manager, reviewer string
	stage, waiting                string
	since                         time.Time
}

// A handoff releases the lease before the next take. Until then the owner
// field still names the sender. On handback the manager stays on the route.
func routeFor(s Sprint) workRoute {
	r := workRoute{manager: s.Manager, reviewer: s.Reviewer, stage: "planned", waiting: "manager", since: s.UpdatedAt}
	if s.Column == "doing" || s.LeaseHolder != "" {
		r.stage, r.waiting = "working", "nobody"
	}
	for _, c := range s.thread {
		switch c.WorkEvent("") {
		case "blocked":
			r.stage, r.waiting, r.since = "blocked", "supervisor", c.At
		case "working", "submitted":
			if r.stage == "blocked" {
				r.stage, r.waiting, r.since = "working", "nobody", c.At
			}
		case "handback":
			rest, ok := strings.CutPrefix(c.Body, "handoff to ")
			target, _, addressed := strings.Cut(rest, ": ")
			if !ok || !addressed {
				continue
			} // the companion release notice
			if strings.EqualFold(target, r.reviewer) {
				r.manager, r.stage, r.waiting = c.Author, "submitted", "reviewer"
			} else {
				if r.supervisor == "" {
					r.supervisor = c.Author
				}
				r.manager, r.stage, r.waiting = target, "handed off", "manager"
			}
			r.since = c.At
		case "taken":
			if !strings.EqualFold(c.Author, r.reviewer) {
				r.manager, r.stage, r.waiting, r.since = c.Author, "working", "nobody", c.At
			}
		}
	}
	if s.LeaseHolder != "" && !strings.EqualFold(s.LeaseHolder, r.reviewer) {
		r.manager = s.LeaseHolder
	}
	return r
}

func sessionRole(b *Board, name string) (string, int64) {
	if name == "" {
		return "", 0
	}
	// A live seat outranks a historical handoff, regardless of card order.
	for _, s := range slices.Backward(b.Sprints) {
		if s.ManagerStatus != "live" || strings.EqualFold(s.LeaseHolder, s.Reviewer) {
			continue
		}
		if strings.EqualFold(name, s.LeaseHolder) || s.leaseInstance != "" && strings.EqualFold(strings.TrimPrefix(name, "instance:"), s.leaseInstance) {
			return "manager", s.ID
		}
	}
	// The board source lists sprints oldest first. Prefer a current seat
	// over a story claim when a manager is also doing the work.
	for _, s := range slices.Backward(b.Sprints) {
		if s.Column == "done" {
			continue
		}
		r := routeFor(s)
		if !s.LeaseStale && s.leaseInstance != "" && strings.EqualFold(strings.TrimPrefix(name, "instance:"), s.leaseInstance) {
			if strings.EqualFold(s.LeaseHolder, r.reviewer) {
				return "reviewer", s.ID
			}
			return "manager", s.ID
		}
		// An explicit handoff identifies the intended recipient. A saved
		// owner alone is never evidence of a current assignment.
		assigned := s.ManagerStatus == "" || s.LeaseHolder != "" && !s.LeaseStale
		pending := r.stage == "handed off" && r.manager != s.Manager
		switch {
		case strings.EqualFold(name, r.reviewer) && strings.EqualFold(name, s.LeaseHolder):
			return "reviewer", s.ID
		case strings.EqualFold(name, r.manager) && (assigned || pending):
			return "manager", s.ID
		case strings.EqualFold(name, r.supervisor):
			return "supervisor", s.ID
		case strings.EqualFold(name, r.reviewer):
			return "reviewer", s.ID
		}
	}
	for _, t := range b.Todos {
		if t.SprintID != 0 && todo.IsOpen(t.Status) && strings.EqualFold(t.Assignee, name) {
			return "worker", t.SprintID
		}
	}
	return "", 0
}

func workPanel() Panel {
	return panel{id: "work", build: func(b *Board) PanelView {
		v := PanelView{ID: "work", Title: "Work in flight", Columns: []string{"id", "title", "supervisor", "manager", "reviewer", "stage", "age_seconds", "waiting_on", "sprint"}}
		add := func(id, title string, sprint int64, r workRoute) {
			var age string
			if !r.since.IsZero() {
				age = itoa(max(0, int64(b.GeneratedAt.Sub(r.since).Seconds())))
			}
			v.Rows = append(v.Rows, []string{id, title, r.supervisor, r.manager, r.reviewer, r.stage, age, r.waiting, itoa(sprint)})
		}
		bySprint := make(map[int64][]Todo)
		for _, t := range b.Todos {
			if t.SprintID == 0 && (t.Status == todo.StatusTodo || !todo.IsOpen(t.Status)) {
				continue
			}
			bySprint[t.SprintID] = append(bySprint[t.SprintID], t)
		}
		addStories := func(s Sprint, r workRoute) {
			for _, t := range bySprint[s.ID] {
				row := r
				row.stage, row.waiting, row.since = "working", "nobody", t.Created
				if t.Status == todo.StatusTodo {
					row.stage, row.waiting = "planned", "manager"
				} else if t.Status == todo.StatusReady {
					row.stage, row.waiting = "prepared", "manager"
				} else if t.Status == todo.StatusDone {
					row.stage = "accepted"
				} else if !todo.IsOpen(t.Status) {
					continue
				}
				for j := len(s.thread) - 1; j >= 0; j-- {
					c := s.thread[j]
					if event := c.WorkEvent(t.ID); event != "" {
						row.since = c.At
						if event == "submitted" {
							row.stage, row.waiting = event, "reviewer"
						} else if event == "accepted" {
							row.stage, row.waiting = event, "nobody"
						}
						break
					}
				}
				if t.Status == todo.StatusSubmitted {
					// Read from state; the thread event above only refines the time.
					row.stage, row.waiting = "submitted", "reviewer"
					if t.Submitted != nil {
						row.since = *t.Submitted
					}
				}
				if t.Status == todo.StatusBlocked {
					row.waiting = "owner"
				}
				add(t.ID, t.Title, s.ID, row)
			}
		}
		for _, s := range slices.Backward(b.Sprints) {
			if s.Column == "done" {
				continue
			}
			r := routeFor(s)
			if s.Column == "backlog" && r.stage == "planned" {
				continue
			}
			add("#"+itoa(s.ID), s.Title, s.ID, r)
			addStories(s, r)
		}
		addStories(Sprint{}, workRoute{}) // active standalone todos
		v.Collapsed = fmt.Sprintf("%d sprint and todo rows", len(v.Rows))
		return v
	}}
}
