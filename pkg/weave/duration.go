package weave

import (
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/otelquery"
	"github.com/qiangli/yoke/pkg/telemetry"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"go.opentelemetry.io/otel/attribute"
)

func init() { otelquery.BoardDurations = ReadDurations }

type DurationSample = otelquery.DurationSample
type DurationRow = otelquery.DurationRow

func LookupDuration(samples []DurationSample, key map[string]string) DurationRow {
	return otelquery.LookupDuration(samples, key)
}

// An unlinked run has a workflow stage but no todo kind. Do not extract
// labels from its title, launch arguments, prompt, workspace or environment.
func weaveDurationAttributes(root string, it *weaveItem) []attribute.KeyValue {
	kind := itemStage(it)
	if len(it.WorkerStories) == 1 {
		ref := it.WorkerStories[0]
		if story, err := todopkg.RepoStore(ref.Repo).Resolve(ref.ID); err == nil && story.ID == ref.ID {
			kind = story.Kind
		}
	}
	venue := "local"
	if it.Sealed != nil {
		venue = "sandbox"
	}
	return []attribute.KeyValue{
		attribute.String("agent", telemetry.PlanningLabel(it.Owner)),
		attribute.String("kind", telemetry.PlanningLabel(kind)),
		attribute.String("repo", telemetry.PlanningLabel(filepath.Base(storyRootIdentity(root)))),
		attribute.Int("size", it.Points),
		attribute.String("venue", venue),
	}
}

// durationStoryKey is shared between the query and planner. Only a
// generation-matched, explicitly linked run may supply missing points.
func durationStoryKey(s *weaveStory, root string, it *issue.Issue) map[string]string {
	points := it.Points
	if points == 0 {
		for _, link := range s.Runs {
			if link.Story != "" && link.Story != it.ID {
				continue
			}
			dir, err := weaveQueueDirForSprintRun(link)
			if err != nil {
				continue
			}
			q, err := loadWeaveQueue(dir)
			if err != nil {
				continue
			}
			run := findWeaveItem(q, link.ID)
			if run == nil || (!link.Born.IsZero() && !link.Born.Equal(run.Created)) {
				continue
			}
			if weaveRunMatchesStory(q.Root, &link, run, s.ID, s.UUID, root, it.ID, it.Weave) {
				points = run.Points
				break
			}
		}
	}
	size := "unknown"
	if points > 0 {
		size = strconv.Itoa(points)
	}
	return map[string]string{"source": "story", "outcome": "submitted", "kind": telemetry.PlanningLabel(it.Kind), "repo": telemetry.PlanningLabel(filepath.Base(storyRootIdentity(root))), "size": size}
}

// A takeover changes attribution, not the start of the work. Measure
// through the first submission, excluding time spent waiting for review.
func storyDurations(s *weaveStory, before time.Time) (map[string]DurationSample, int) {
	dropped := 0
	type claim struct {
		start time.Time
		agent string
	}
	claims := map[string]claim{}
	out := map[string]DurationSample{}
	for _, e := range s.Thread {
		if e.At.IsZero() || (!before.IsZero() && !e.At.Before(before)) {
			continue
		}
		fields := strings.SplitN(e.Body, " ", 5)
		if len(fields) < 4 || fields[2] != "story" || (e.Author != "" && e.Author != fields[0]) {
			continue
		}
		id := strings.TrimSuffix(fields[3], ":")
		c := claims[id]
		switch fields[1] {
		case "claimed", "TOOK":
			if e.Kind != "system" {
				continue
			}
			if c.start.IsZero() {
				c.start = e.At
			}
			c.agent = telemetry.PlanningLabel(fields[0])
			claims[id] = c
		case "yielded":
			delete(claims, id)
		case "submitted":
			// Older boards recorded submissions as decisions.
			if e.Kind != kindSubmit && e.Kind != "decision" {
				continue
			}
			if c.start.IsZero() || e.At.Before(c.start) {
				continue
			}
			delete(claims, id)
			// Near-instant submissions often record work already done elsewhere.
			if e.At.Sub(c.start) < time.Minute {
				dropped++
				continue
			}
			out[id] = DurationSample{
				Key: map[string]string{
					"source": "story", "outcome": "submitted", "agent": c.agent,
					"kind": "unknown", "repo": "unknown", "size": "unknown",
					"venue": "unknown", "band": "unknown",
				},
				MS: e.At.Sub(c.start).Milliseconds(),
			}
		}
	}
	return out, dropped
}

// ReadDurations reads completed story history from the latest 128 board
// cards with observations. A nonzero ID excludes the target sprint and any
// results which weren't known when its first time-box opened.
func ReadDurations(excludeSprint int64) ([]DurationSample, int, error) {
	dropped := 0
	dir, err := sprintStoreDir()
	if err != nil {
		return nil, 0, err
	}
	board, err := loadWeaveQueue(dir)
	if err != nil {
		return nil, 0, err
	}
	var before time.Time
	if target := findWeaveStory(board, excludeSprint); target != nil && len(target.Boxes) > 0 {
		before = target.Boxes[0].StartedAt
	}
	type index map[string][]*issue.Issue
	stores := map[string]index{}
	var out []DurationSample
	cards := 0
	for i := len(board.Stories) - 1; i >= 0 && cards < 128; i-- {
		s := board.Stories[i]
		if s.ID == excludeSprint {
			continue
		}
		samples, n := storyDurations(s, before)
		dropped += n
		if len(samples) == 0 {
			continue
		}
		cards++
		for _, root := range sprintStoryRoots(s) {
			id := storyRootIdentity(root)
			if stores[id] == nil {
				items, err := todopkg.List(todopkg.RepoStore(root), "")
				if err != nil {
					return nil, 0, err
				}
				stores[id] = index{}
				for _, it := range items {
					short := shortSprintStoryID(it.ID)
					stores[id][short] = append(stores[id][short], it)
				}
			}
			for short, sample := range samples {
				for _, it := range stores[id][short] {
					if !storyBelongsToSprint(it, s) {
						continue
					}
					for k, v := range durationStoryKey(s, root, it) {
						sample.Key[k] = v
					}
				}
			}
		}
		for _, sample := range samples {
			out = append(out, sample)
		}
	}
	return out, dropped, nil
}
