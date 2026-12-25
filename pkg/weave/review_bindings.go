package weave

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Older clients rewrite the entire board, dropping unfamiliar fields. Mirror
// only live bindings under queue.lock. An inline binding in a new queue is
// authoritative, even when a reader races publication of its new mirror.
type reviewBinding struct {
	Reviewer, Owner, Holder string
	Epoch                   uint64
	Handoff                 time.Time
	Session, Start, Manager string
	Offer                   *reviewOffer
}

func lastHandoff(s *weaveStory) time.Time {
	for i := len(s.Thread) - 1; i >= 0; i-- {
		e := s.Thread[i]
		if e.Kind == kindStage && strings.HasPrefix(e.Body, "handoff to ") {
			return e.At
		}
	}
	return time.Time{}
}

func reviewHolder(s *weaveStory) string {
	if s.Lease != nil {
		return s.Lease.Holder
	}
	return ""
}

func (b reviewBinding) matches(s *weaveStory) bool {
	if b.Reviewer != s.Reviewer || !b.Handoff.Equal(lastHandoff(s)) {
		return false
	}
	holder := reviewHolder(s)
	if b.Epoch == s.LeaseEpoch && b.Owner == s.Owner && b.Holder == holder {
		return true
	}
	// A handoff releases the outgoing lease before the named manager
	// takes it. Allow that exact next acquisition by an older client.
	return b.Holder == "" && b.Manager != "" && holder == b.Manager && s.Owner == holder && s.LeaseEpoch == b.Epoch+1
}

const reviewBindingsFile = "review-bindings.json"

func restoreReviewBindings(dir string, q *weaveQueue) error {
	if len(q.Stories) == 0 {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(dir, reviewBindingsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var records map[string]reviewBinding
	if err = json.Unmarshal(data, &records); err != nil {
		return err
	}
	for _, s := range q.Stories {
		if s.Reviewer == "" || s.ReviewerSession != "" || !(sprintColumnOpen(s.Column) || s.Column == "backlog") {
			continue
		}
		if b, ok := records[s.UUID]; ok && b.matches(s) {
			s.ReviewerSession, s.ReviewerStart, s.AssignedManager, s.Offer = b.Session, b.Start, b.Manager, b.Offer
		}
	}
	return nil
}

func saveReviewBindings(dir string, q *weaveQueue) error {
	records := map[string]reviewBinding{}
	for _, s := range q.Stories {
		if s.Reviewer == "" || s.ReviewerSession == "" || !(sprintColumnOpen(s.Column) || s.Column == "backlog") {
			continue
		}
		if s.UUID == "" {
			mintSprintHandles(q)
		}
		records[s.UUID] = reviewBinding{Reviewer: s.Reviewer, Owner: s.Owner, Holder: reviewHolder(s), Epoch: s.LeaseEpoch, Handoff: lastHandoff(s), Session: s.ReviewerSession, Start: s.ReviewerStart, Manager: s.AssignedManager, Offer: s.Offer}
	}
	path := filepath.Join(dir, reviewBindingsFile)
	if len(records) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(records)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".review-bindings-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
