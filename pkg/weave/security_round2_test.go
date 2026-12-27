package weave

import (
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func secSetup(t *testing.T) (*sprintLinkStoryFixture, string) {
	f, second, _ := budgetFixture(t)
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
		s := findWeaveStory(q, 1)
		ss, err := sprintStories(s)
		if err != nil {
			return err
		}
		m := map[string]string{}
		for _, it := range ss {
			var x *issue.Issue = it
			m[x.ID] = todopkg.StoryDigest(x)
		}
		s.Budget.Contract = true
		s.Budget.Onboarding = &contractTerms{Repository: "fixture/project", RepositoryID: 10, Github: "worker", GithubID: 20, Deadline: time.Now().Add(time.Hour), Stories: m}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return f, second
}
func dl(t *testing.T, f *sprintLinkStoryFixture, act, story, pr, head string, extra ...string) error {
	a := []string{"budget", "delivery", act, "1", story, "--head", head}
	if act == "observe" {
		a = append(a, "--repo-id", "10", "--pr", pr, "--author-id", "20", "--fork-id", "11", "--base", "main")
	}
	_, se, err := f.run(t, append(a, extra...)...)
	t.Logf("%s story=%s pr=%s: err=%v %s", act, story[:6], pr, err, strings.TrimSpace(se))
	return err
}
func TestSecOnePRTwoStories(t *testing.T) {
	f, second := secSetup(t)
	h := strings.Repeat("a", 40)
	if err := dl(t, f, "observe", f.story.ID, "7", h); err != nil {
		t.Fatal(err)
	}
	if err := dl(t, f, "observe", second, "7", h); err == nil {
		t.Fatal("same PR served a second story")
	}
	s := secCard(t, f)
	if err := requireMergedDelivery(s.Budget, second); err == nil {
		t.Fatal("second story passed merge gate")
	}
}
func TestSecOnePRAcrossSprints(t *testing.T) {
	f, _ := secSetup(t)
	h := strings.Repeat("a", 40)
	if err := dl(t, f, "observe", f.story.ID, "7", h); err != nil {
		t.Fatal(err)
	}
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
		if err := deliveryIdentityAvailable(q, 2, "different-story", 10, 7, ""); err == nil {
			t.Fatal("PR reused across sprints")
		}
		if err := deliveryIdentityAvailable(q, 2, "different-story", 10, 8, ""); err != nil {
			t.Fatal(err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSecMergeCommitAcrossStories(t *testing.T) {
	f, _ := secSetup(t)
	m := strings.Repeat("b", 40)
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
		s := findWeaveStory(q, 1)
		s.Budget.Deliveries = append(s.Budget.Deliveries, deliveryRecord{Story: f.story.ID, RepositoryID: 10, PR: 7, MergeCommit: m})
		if err := deliveryIdentityAvailable(q, 1, "another-story", 10, 8, m); err == nil {
			t.Fatal("merge commit reused")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
func TestSecWrongPRSticksAndRebind(t *testing.T) {
	f, _ := secSetup(t)
	h := strings.Repeat("a", 40)
	if err := dl(t, f, "observe", f.story.ID, "8", h); err != nil {
		t.Fatal(err)
	}
	if err := dl(t, f, "observe", f.story.ID, "9", strings.Repeat("c", 40)); err == nil {
		t.Fatal("silent PR switch")
	}
	_, se, err := f.run(t, "budget", "delivery", "rebind", "1", f.story.ID, "--pr", "9", "--reason", "owner changed target")
	if err != nil {
		t.Fatalf("rebind: %v %s", err, se)
	}
	if err := dl(t, f, "observe", f.story.ID, "9", strings.Repeat("c", 40)); err != nil {
		t.Fatal(err)
	}
	row, ok, err := latestDelivery(secCard(t, f).Budget, f.story.ID)
	if err != nil || !ok || row.RebindReason != "owner changed target" {
		t.Fatalf("rebind reason missing: %+v %v", row, err)
	}
}

func TestSecLateFirstObservation(t *testing.T) {
	f, _ := secSetup(t)
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
		findWeaveStory(q, 1).Budget.Onboarding.Deadline = time.Now().Add(-time.Hour)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h := strings.Repeat("a", 40)
	if err := dl(t, f, "observe", f.story.ID, "7", h); err == nil {
		t.Fatal("late first PR accepted without owner reason")
	}
	if err := dl(t, f, "observe", f.story.ID, "7", h, "--late-ok", "owner checked late"); err != nil {
		t.Fatal(err)
	}
	row, ok, err := latestDelivery(secCard(t, f).Budget, f.story.ID)
	if err != nil || !ok || row.LateReason != "owner checked late" {
		t.Fatalf("late reason missing: %+v %v", row, err)
	}
}
func TestSecSpoofAndExactReview(t *testing.T) {
	f, _ := secSetup(t)
	own := budgetOwner(secCard(t, f))
	for _, k := range []string{"BASHY_PRINCIPAL", "WEAVE_CONDUCTOR", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_SESSION_ID", sprintLeaseTokenEnv} {
		t.Setenv(k, "")
	}
	t.Setenv("BASHY_AGENT", "contractor-agent")
	h := strings.Repeat("a", 40)
	if err := dl(t, f, "observe", f.story.ID, "7", h); err == nil {
		t.Fatal("contractor wrote ledger")
	}
	t.Setenv("BASHY_AGENT", own)
	if err := dl(t, f, "observe", f.story.ID, "7", h); err != nil {
		t.Fatal(err)
	}
	if err := dl(t, f, "checks", f.story.ID, "7", h, "--result", "passed"); err != nil {
		t.Fatal(err)
	}
	if err := dl(t, f, "intent", f.story.ID, "7", h); err == nil {
		t.Fatal("intent without review")
	}
	if err := dl(t, f, "intent", f.story.ID, "7", h, "--reviewed", h, "--reviewer", own); err == nil {
		t.Fatal("intent passed incomplete acceptance preflight")
	}
}

func secCard(t *testing.T, f *sprintLinkStoryFixture) *weaveStory {
	var s *weaveStory
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error { s = findWeaveStory(q, 1); return nil }); err != nil {
		t.Fatal(err)
	}
	return s
}
