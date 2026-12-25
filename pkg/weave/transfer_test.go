package weave

import (
	"github.com/qiangli/yoke/pkg/bus"
	"strings"
	"testing"
	"time"
)

func transferFixture() (*weaveQueue, bus.ProvenCaller, bus.ProvenCaller) {
	q := &weaveQueue{}
	for i := range 3 {
		s := &weaveStory{ID: int64(i + 1), Column: "doing", Reviewer: "first", ReviewerSession: "old", ReviewerStart: "1", Lease: &weaveStoryLease{Holder: "manager"}, AssignedManager: "manager"}
		if i == 1 {
			s.Column = "backlog"
		}
		if i == 2 {
			s.Column = "done"
		}
		q.Stories = append(q.Stories, s)
	}
	return q, bus.ProvenCaller{Session: "old", Start: "1"}, bus.ProvenCaller{Session: "next", Start: "2"}
}
func TestTodayTransfer(t *testing.T) {
	q, old, next := transferFixture()
	now := time.Now()
	if _, err := offerReview(q, next, old, "bad", now); err == nil {
		t.Fatal("unrelated caller")
	}
	id, err := offerReview(q, old, next, "open, decided, waiting", now)
	if err != nil {
		t.Fatal(err)
	}
	if confirmReview(q, old, id, now) == nil {
		t.Fatal("self confirmation")
	}
	if err := confirmReview(q, next, id, now); err != nil {
		t.Fatal(err)
	}
	for _, s := range q.Stories[:2] {
		if s.Reviewer != "next" || s.Lease.Holder != "manager" || s.ReviewerSession != "next" || s.ReviewerStart != "2" {
			t.Fatal(s)
		}
	}
	if q.Stories[2].Reviewer != "first" {
		t.Fatal("closed sprint changed")
	}
	if _, err := offerReview(q, old, next, "again", now); err == nil {
		t.Fatal("old supervisor retained authority")
	}
}
func TestTodayTransferTimeout(t *testing.T) {
	q, old, next := transferFixture()
	now := time.Now()
	id, err := offerReview(q, old, next, "brief", now)
	if err != nil {
		t.Fatal(err)
	}
	late := now.Add(time.Hour)
	if confirmReview(q, next, id, late) == nil || q.Stories[0].Reviewer != "first" || !strings.Contains(q.Stories[0].transferStatus(late), "not confirmed") {
		t.Fatal(q.Stories)
	}
}

func TestTodayOfferFailure(t *testing.T) {
	q, old, next := transferFixture()
	id, err := offerReview(q, old, next, "brief", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cancelOffer(q, id)
	if q.Stories[0].Offer != nil || confirmReview(q, next, id, time.Now()) == nil {
		t.Fatal("failed brief still confirmable")
	}
	id, err = offerReview(q, old, next, "second", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cancelOffer(q, "outdated")
	if confirmReview(q, next, id, time.Now()) != nil {
		t.Fatal("discarded newer offer")
	}
}
