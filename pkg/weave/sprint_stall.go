package weave

import (
	"errors"
	"fmt"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
)

// NotifySessionStall uses the sprint thread as the durable cursor. Two
// overlapping refreshes of the same silent interval produce one wake.
func NotifySessionStall(id int64, session string, last time.Time) error {
	dir, err := sprintStoreDir()
	if err != nil {
		return err
	}
	body := fmt.Sprintf("Sprint #%d session %s stalled, last progress %s. Inspect with bashy chat attach %s", id, session, last.UTC().Format(time.RFC3339Nano), session)
	unchanged := errors.New("no new stall")
	err = withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, id)
		if s == nil || !sprintColumnOpen(s.Column) {
			return unchanged
		}
		for _, c := range s.Thread {
			if c.Kind == "stalled" && c.Body == body {
				return unchanged
			}
		}
		if s.Reviewer != "" {
			if err := bus.SendReview("steward", s.Reviewer, sprintTopic(id), body); err != nil {
				return fmt.Errorf("reviewer %s not notified: %w; retry with bashy steward gauges", s.Reviewer, err)
			}
		}
		weaveStoryAppend(s, "steward", "stalled", body)
		return nil
	})
	if errors.Is(err, unchanged) {
		return nil
	}
	return err
}
