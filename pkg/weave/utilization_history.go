package weave

import (
	"sort"
	"strings"
	"time"
)

// UtilizationEvent is evidence of an acceptance by the submitter or a
// bounded board gap. A gap is a proxy, never proof of idle host capacity.
type UtilizationEvent struct {
	Agent    string
	At       time.Time
	GapStart time.Time
}

// ReadUtilizationEvents excludes freeform notes and attributes a decision
// to the last submission in its claim lifecycle, never to the reviewer.
func ReadUtilizationEvents() ([]UtilizationEvent, error) {
	dir, err := sprintStoreDir()
	if err != nil {
		return nil, err
	}
	board, err := loadWeaveQueue(dir)
	if err != nil {
		return nil, err
	}
	type event struct {
		sprint  int64
		comment weaveComment
	}
	var events []event
	for _, s := range board.Stories {
		for _, c := range s.Thread {
			if !c.At.IsZero() && (c.Kind == "system" || c.Kind == kindSubmit || c.Kind == "decision") {
				events = append(events, event{s.ID, c})
			}
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].comment.At.Before(events[j].comment.At) })
	type story struct {
		sprint int64
		id     string
	}
	pending := map[story]time.Time{}
	submitted := map[story]string{}
	claimed := map[story]string{}
	active := map[string]int{}
	type seat struct {
		sprint int64
		agent  string
	}
	type release struct {
		sprint int64
		at     time.Time
	}
	released := map[string]release{}
	var out []UtilizationEvent
	for _, e := range events {
		c := e.comment
		f := strings.SplitN(c.Body, " ", 5)
		if len(f) < 4 {
			continue
		}
		if c.Kind == "system" && f[0] == "linked" && f[1] == "story" {
			k := story{e.sprint, shortSprintStoryID(f[2])}
			if claimed[k] == "" && pending[k].IsZero() {
				pending[k] = c.At
			}
			continue
		}
		if f[2] != "story" || c.Author != "" && c.Author != f[0] {
			continue
		}
		k := story{e.sprint, strings.TrimSuffix(f[3], ":")}
		who := seat{e.sprint, f[0]}
		switch f[1] {
		case "claimed", "TOOK":
			if c.Kind != "system" {
				continue
			}
			if prior := claimed[k]; prior != "" {
				active[prior]--
			}
			// Only gaps bracketed in the same sprint, limited to the time
			// this specific story was known pending and no other claim was held.
			if last, link := released[who.agent], pending[k]; active[who.agent] == 0 && last.sprint == who.sprint && !last.at.IsZero() && !link.IsZero() {
				start := last.at
				if link.After(start) {
					start = link
				}
				if start.Before(c.At) {
					out = append(out, UtilizationEvent{Agent: who.agent, At: c.At, GapStart: start})
				}
			}
			delete(released, who.agent)
			delete(submitted, k)
			delete(pending, k)
			claimed[k] = who.agent
			active[who.agent]++
		case "submitted", "yielded":
			if c.Kind != kindSubmit && c.Kind != "decision" {
				continue
			}
			if claimed[k] == who.agent {
				active[who.agent]--
				delete(claimed, k)
				if active[who.agent] == 0 {
					released[who.agent] = release{who.sprint, c.At}
				}
			}
			if f[1] == "submitted" {
				submitted[k] = who.agent
			} else {
				delete(submitted, k)
				pending[k] = c.At
			}
		case "accepted":
			if c.Kind == "decision" && submitted[k] != "" {
				out = append(out, UtilizationEvent{Agent: submitted[k], At: c.At})
				delete(submitted, k)
			}
		}
	}
	return out, nil
}
