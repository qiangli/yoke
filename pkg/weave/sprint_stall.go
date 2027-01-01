package weave

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// sprintStallLastActivity is the last thread entry on the sprint, for evidence.
func sprintStallLastActivity(s *weaveStory) string {
	if s == nil || len(s.Thread) == 0 {
		if s != nil && s.Lease != nil && !s.Lease.At.IsZero() {
			return fmt.Sprintf("lease heartbeat at %s", s.Lease.At.UTC().Format(time.RFC3339))
		}
		return "no thread activity recorded"
	}
	c := s.Thread[len(s.Thread)-1]
	return fmt.Sprintf("%s by %s at %s: %s", c.Kind, c.Author, c.At.UTC().Format(time.RFC3339), c.Body)
}

// fileSprintStallItem files one backlog item for a stalled or parked sprint.
// Best effort and bounded: the caller ignores the error so stall handling
// never fails because the backlog could not be written. Intake only files;
// it never dispatches, nudges or repairs. Repeats tally by signature and
// add no second file (issue.File).
func fileSprintStallItem(s *weaveStory, kind, detail string, stalledFor time.Duration) error {
	if s == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, _, err := todopkg.ResolveStore(todopkg.DefaultOwner, false, true, "")
	if err != nil {
		return fmt.Errorf("resolve host todo store for stall filing: %w; fix: run bashy todo list --user", err)
	}
	reporter, err := bus.ResolveAuthoredActor("")
	if err != nil {
		reporter = todopkg.DefaultOwner
	}
	title := s.Title
	if title == "" {
		title = "untitled"
	}
	text := fmt.Sprintf("Sprint #%d %q %s: %s; stalled for %s; last activity: %s",
		s.ID, title, kind, detail, roundDur(stalledFor), sprintStallLastActivity(s))
	sig := fmt.Sprintf("stall:%d:%s", s.ID, kind)
	_, err = issue.File(ctx, store, issue.Issue{
		Source: "stall", Kind: issue.KindBug, Text: text, Reporter: reporter,
		Tier: "owner", Signature: sig,
	})
	if err != nil {
		return fmt.Errorf("file stall backlog item for sprint #%d: %w; fix: run bashy feedback request --kind bug --source stall --signature %s %q", s.ID, err, sig, text)
	}
	return nil
}

// fileParkedSprintItem files the parked-sprint backlog item (source stall,
// kind parked, stable per sprint).
func fileParkedSprintItem(s *weaveStory, detail string) error {
	if s == nil {
		return nil
	}
	return fileSprintStallItem(s, "parked", detail, 0)
}

// sprintParkedMarker reports whether the thread shows the sprint was parked.
func sprintParkedMarker(s *weaveStory) (string, bool) {
	if s == nil || s.Column != "backlog" {
		return "", false
	}
	for i := len(s.Thread) - 1; i >= 0; i-- {
		b := s.Thread[i].Body
		if strings.Contains(strings.ToLower(b), "parked") {
			return b, true
		}
	}
	return "", false
}

// fileParkedSprints files one item per parked sprint in the snapshot.
// Called from stall detection so a sprint parked by the steward's reap
// (which this change must not touch) still gets its backlog item on the
// next detection pass; issue.File dedupes repeats by signature.
func fileParkedSprints(stories []*weaveStory) {
	for _, s := range stories {
		if detail, ok := sprintParkedMarker(s); ok {
			_ = fileParkedSprintItem(s, detail)
		}
	}
}

// NotifySessionStall uses the sprint thread as the durable cursor. Two
// overlapping refreshes of the same silent interval produce one wake.
func NotifySessionStall(id int64, session string, last time.Time) error {
	dir, err := sprintStoreDir()
	if err != nil {
		return err
	}
	body := fmt.Sprintf("Sprint #%d session %s stalled, last progress %s. Inspect with bashy chat attach %s", id, session, last.UTC().Format(time.RFC3339Nano), session)
	unchanged := errors.New("no new stall")
	var snapshot *weaveStory
	var parked []*weaveStory
	err = withWeaveQueueLock(dir, func(q *weaveQueue) error {
		for _, st := range q.Stories {
			cp := *st
			parked = append(parked, &cp)
		}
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
			if role, _ := deliverySeat(sprintReviewerHolder(s.Reviewer)); role != "" {
				weaveStoryAppend(s, "steward", "review-blocked", "The "+role+" coordinates work. Please choose an independent reviewer or escalate.")
			} else if err := bus.SendReview("steward", s.Reviewer, sprintTopic(id), body); err != nil {
				return fmt.Errorf("reviewer %s not notified: %w; retry with bashy steward gauges", s.Reviewer, err)
			}
		}
		weaveStoryAppend(s, "steward", "stalled", body)
		cp := *s
		snapshot = &cp
		return nil
	})
	if errors.Is(err, unchanged) {
		// Even with no new stall, a parked sprint in the board gets its item.
		fileParkedSprints(parked)
		return nil
	}
	if err != nil {
		return err
	}
	fileParkedSprints(parked)
	if snapshot != nil {
		_ = fileSprintStallItem(snapshot, "session-stall", body, time.Since(last))
	}
	return nil
}
