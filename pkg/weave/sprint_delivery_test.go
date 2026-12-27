package weave

import (
	"strings"
	"sync"
	"testing"
	"time"

	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func TestRepositoryDeliveryRequiresCompleteLatestMerge(t *testing.T) {
	b := &sprintBudget{Onboarding: &contractTerms{Repository: "sample/project", RepositoryID: 1, GithubID: 3}}
	for _, rows := range [][]deliveryRecord{nil, {{Story: "story", HeadSHA: "head", State: "merged"}}} {
		b.Deliveries = rows
		if err := requireMergedDelivery(b, "story"); err == nil || !strings.Contains(err.Error(), "job check") {
			t.Fatalf("incomplete delivery accepted: %v", err)
		}
	}
	b.Deliveries = []deliveryRecord{{Story: "story", TermsDigest: deliveryTermsDigest(b.Onboarding), RepositoryID: 1, PR: 2, AuthorID: 3, ForkID: 4, Base: "main", HeadSHA: strings.Repeat("a", 40), SeenAt: time.Now(), Attempt: 1, CheckResult: "passed", State: "merged", MergeCommit: strings.Repeat("b", 40)}}
	if err := requireMergedDelivery(b, "story"); err != nil {
		t.Fatal(err)
	}
	accepted := time.Now().UTC()
	b.Accepted = map[string]time.Time{"story": accepted}
	if err := appendDeliveryAccepted(b, "story", accepted); err != nil {
		t.Fatal(err)
	}
	if len(b.Deliveries) != 2 || b.Deliveries[0].State != "merged" || b.Deliveries[1].State != "accepted" || !b.Deliveries[1].AcceptedAt.Equal(accepted) {
		t.Fatalf("acceptance did not append: %+v", b.Deliveries)
	}
	if err := requireAcceptedDelivery(b, "story"); err != nil {
		t.Fatal(err)
	}
	if err := appendDeliveryAccepted(b, "story", accepted); err != nil || len(b.Deliveries) != 2 {
		t.Fatalf("acceptance retry appended again: %v %+v", err, b.Deliveries)
	}
	b.Deliveries = append(b.Deliveries, deliveryRecord{Story: "story", HeadSHA: strings.Repeat("c", 40), Attempt: 2})
	if err := requireMergedDelivery(b, "story"); err == nil {
		t.Fatal("a newer unmerged head bypassed the guard")
	}
}

func TestDeliveryLedgerSerializesIntentAndKeepsAttempts(t *testing.T) {
	f, _, _ := budgetFixture(t)
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
		s := findWeaveStory(q, 1)
		s.Budget.Onboarding = &contractTerms{Repository: "fixture/project", RepositoryID: 10, Github: "worker", GithubID: 20, Stories: map[string]string{f.story.ID: todopkg.StoryDigest(f.story)}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	headA, headB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	observe := func(head string) {
		t.Helper()
		if _, stderr, err := f.run(t, "budget", "delivery", "observe", "1", f.story.ID, "--repo-id", "10", "--pr", "7", "--author-id", "20", "--fork-id", "11", "--base", "main", "--head", head); err != nil {
			t.Fatalf("observe: %v %s", err, stderr)
		}
	}
	observe(headA)
	if _, stderr, err := f.run(t, "budget", "delivery", "checks", "1", f.story.ID, "--head", headA, "--result", "passed"); err != nil {
		t.Fatalf("checks: %v %s", err, stderr)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := f.run(t, "budget", "delivery", "intent", "1", f.story.ID, "--head", headA)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent approvals: %d intents succeeded, want one", successes)
	}
	observe(headB)
	if _, _, err := f.run(t, "budget", "delivery", "merged", "1", f.story.ID, "--head", headA, "--merge-commit", strings.Repeat("c", 40)); err == nil {
		t.Fatal("stale head marked merged")
	}
	v := budgetJSON(t, f, "budget", "show", "1")
	if len(v.Deliveries) != 4 || v.Deliveries[0].Attempt != 1 || v.Deliveries[3].Attempt != 2 || v.Deliveries[3].HeadSHA != headB {
		t.Fatalf("lost append-only attempts: %+v", v.Deliveries)
	}
}
