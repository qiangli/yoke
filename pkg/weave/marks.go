package weave

import (
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/otelquery"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func init() { otelquery.BoardMarks = ReadMarks }

// featureKinds are the kinds that count as delivered when accepted; a bug
// fix or a chore is closed work, not delivery.
var featureKinds = map[string]bool{"story": true, "feature": true, "enhancement": true, "requirement": true}

// ReadMarks counts the board for `bashy otel query marks` (S914 W1).
func ReadMarks(from, now time.Time) (otelquery.Marks, error) {
	dir, err := sprintStoreDir()
	if err != nil {
		return otelquery.Marks{}, err
	}
	board, err := loadWeaveQueue(dir)
	if err != nil {
		return otelquery.Marks{}, err
	}
	return boardMarks(board, from, now)
}

func boardMarks(board *weaveQueue, from, now time.Time) (otelquery.Marks, error) {
	var m otelquery.Marks
	in := func(t time.Time) bool { return !t.IsZero() && !t.Before(from) && !t.After(now) }

	// The board files: every story store the sprints name, once.
	seenRoot := map[string]bool{}
	byShort := map[string]*issue.Issue{}
	var items []*issue.Issue
	openSprint := map[string]bool{}
	openSprintNum := map[int64]bool{}
	for _, s := range board.Stories {
		if s.SupersededBy != "" {
			for _, e := range s.Thread {
				if in(e.At) && strings.HasPrefix(e.Body, "superseded by ") {
					m.Superseded++
					break
				}
			}
		}
		if s.Column != "done" {
			m.OpenSprints++
			openSprint[s.UUID] = true
			openSprintNum[s.ID] = true
		}
		for _, root := range sprintStoryRoots(s) {
			id := storyRootIdentity(root)
			if seenRoot[id] {
				continue
			}
			seenRoot[id] = true
			list, err := todopkg.List(todopkg.RepoStore(root), "")
			if err != nil {
				return m, err
			}
			for _, it := range list {
				items = append(items, it)
				if short := shortSprintStoryID(it.ID); byShort[short] == nil {
					byShort[short] = it
				}
			}
		}
	}
	for _, it := range items {
		if in(it.Created) {
			m.Opened++
		}
		if it.Closed != nil && in(*it.Closed) && todopkg.IsClosed(it.Status) {
			m.Closed++
		}
		inOpenSprint := it.SprintID != "" && openSprint[it.SprintID] || it.SprintID == "" && it.Sprint != 0 && openSprintNum[it.Sprint]
		if inOpenSprint && !todopkg.IsClosed(it.Status) {
			m.OpenInSprints++
		}
	}

	// The board's events: acceptances and the submissions still waiting.
	events := false
	delivered := map[string]bool{}
	waiting := map[string]time.Time{}
	for _, s := range board.Stories {
		for _, e := range s.Thread {
			if e.At.After(now) {
				continue
			}
			if in(e.At) {
				events = true
			}
			f := strings.Fields(e.Body)
			if len(f) < 4 || f[2] != "story" {
				continue
			}
			id := strings.TrimSuffix(f[3], ":")
			switch f[1] {
			case "submitted":
				if e.Kind == kindSubmit || e.Kind == "decision" {
					waiting[id] = e.At
				}
			case "accepted":
				delete(waiting, id)
				if e.Kind == "decision" && in(e.At) {
					if it := byShort[id]; it != nil && featureKinds[it.Kind] {
						delivered[id] = true
					}
				}
			case "rejected", "yielded", "claimed", "TOOK":
				delete(waiting, id)
			}
		}
	}
	if events {
		m.Source = otelquery.MarksFromEvents
		m.Delivered = len(delivered)
		for id, at := range waiting {
			if it := byShort[id]; it != nil && todopkg.IsClosed(it.Status) {
				continue
			}
			if age := now.Sub(at); age.Milliseconds() > m.OldestSubmittedAgeMS {
				m.OldestSubmitted, m.OldestSubmittedAgeMS = id, age.Milliseconds()
			}
		}
		return m, nil
	}
	m.Source = otelquery.MarksFromFiles
	m.Message = "no board events in the window: delivered counts feature stories closed done, and the oldest submitted story is aged from its creation"
	for _, it := range items {
		if it.Status == todopkg.StatusDone && it.Closed != nil && in(*it.Closed) && featureKinds[it.Kind] {
			m.Delivered++
		}
		if it.Status == todopkg.StatusSubmitted {
			if age := now.Sub(it.Created); age.Milliseconds() > m.OldestSubmittedAgeMS {
				m.OldestSubmitted, m.OldestSubmittedAgeMS = shortSprintStoryID(it.ID), age.Milliseconds()
			}
		}
	}
	return m, nil
}
