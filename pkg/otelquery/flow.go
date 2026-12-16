package otelquery

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// Flow numbers per story, read from the OTel trace store — the same sprint
// event spans the verbs in yoke/pkg/weave record where the board line is
// written. One query returns, per story, the wait for review (submit to
// accept) and the dispatch-to-merged time. Definitions follow story
// 5fb03ac38bfc: review wait is submit→accept per story, with submitted but
// not yet accepted flagged, not averaged in.
//
// Stories with a missing endpoint are reported with the endpoint marked, so
// "submitted, not yet accepted" reads as a fact about the board, never as a
// zero duration.
type StoryFlow struct {
	Story            string         `json:"story"`
	ReviewWait       *time.Duration `json:"review_wait,omitempty"`
	DispatchToMerged *time.Duration `json:"dispatch_to_merged,omitempty"`
	Submitted        bool           `json:"submitted"`
	Accepted         bool           `json:"accepted"`
	Dispatched       bool           `json:"dispatched"`
	Merged           bool           `json:"merged"`
}

type FlowReport struct {
	Sprint  string      `json:"sprint"`
	Stories []StoryFlow `json:"stories"`
}

// Flow returns per-story review wait and dispatch-to-merged for one sprint,
// read from the sprint's event spans in the OTel trace store.
func (c *Client) Flow(ctx context.Context, sprintID string, since time.Duration) (FlowReport, error) {
	rep := FlowReport{Sprint: sprintID}
	if sprintID == "" {
		return rep, fmt.Errorf("otel flow: sprint id required")
	}
	// Select by span name (the store buries attribute names under origin
	// prefixes, so LogsQL cannot filter them); keep the run in code.
	query := fmt.Sprintf(`name:*sprint-%s*`, sprintID)
	rows, _, err := c.logRows(ctx, backendTraces, query, since, costRowLimit+1)
	if err != nil {
		return rep, err
	}
	type marks struct {
		dispatched, submitted, accepted, merged time.Time
	}
	byStory := map[string]*marks{}
	for _, r := range capRows(rows, costRowLimit) {
		if field(r, "cicd.pipeline.run.id") != sprintID {
			continue
		}
		story := field(r, "cicd.pipeline.task.name")
		if story == "" {
			continue
		}
		at := rowTime(r)
		if at.IsZero() {
			continue
		}
		m := byStory[story]
		if m == nil {
			m = &marks{}
			byStory[story] = m
		}
		switch field(r, "cicd.pipeline.action.name") {
		case "dispatch":
			if m.dispatched.IsZero() || at.Before(m.dispatched) {
				m.dispatched = at
			}
		case "submit":
			if m.submitted.IsZero() || at.After(m.submitted) {
				m.submitted = at
			}
		case "accept":
			if m.accepted.IsZero() || at.After(m.accepted) {
				m.accepted = at
			}
		case "merge":
			if m.merged.IsZero() || at.After(m.merged) {
				m.merged = at
			}
		}
	}
	for story, m := range byStory {
		sf := StoryFlow{Story: story}
		if !m.dispatched.IsZero() {
			sf.Dispatched = true
		}
		if !m.submitted.IsZero() {
			sf.Submitted = true
		}
		if !m.accepted.IsZero() {
			sf.Accepted = true
		}
		if !m.merged.IsZero() {
			sf.Merged = true
		}
		if sf.Submitted && sf.Accepted && !m.accepted.Before(m.submitted) {
			d := m.accepted.Sub(m.submitted)
			sf.ReviewWait = &d
		}
		if sf.Dispatched && sf.Merged && !m.merged.Before(m.dispatched) {
			d := m.merged.Sub(m.dispatched)
			sf.DispatchToMerged = &d
		}
		rep.Stories = append(rep.Stories, sf)
	}
	sort.Slice(rep.Stories, func(i, j int) bool { return rep.Stories[i].Story < rep.Stories[j].Story })
	return rep, nil
}

// rowTime reads a Victoria log row's timestamp. _time is RFC3339Nano;
// fall back to start_time, then leave it zero (the caller skips the row).
func rowTime(r map[string]any) time.Time {
	for _, k := range []string{"_time", "start_time"} {
		v, ok := r[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case string:
			for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05.999999999 -0700 MST"} {
				if t, err := time.Parse(layout, x); err == nil {
					return t
				}
			}
		case float64:
			return time.Unix(int64(x)/1e9, int64(x)%1e9).UTC()
		}
	}
	return time.Time{}
}
