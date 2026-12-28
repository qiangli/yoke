package weave

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/boundary"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func readyDeliveryMembers(t *testing.T, f *sprintLinkStoryFixture) {
	t.Helper()
	hub := cloudboxfake.New(t)
	const buyer, worker = "buyer@example.invalid", "worker@example.invalid"
	ownerToken, workerToken := hub.AddOwner(buyer), hub.AddOwner(worker)
	hub.SeedProfile(buyer, social.Profile{ID: "buyer", Visibility: social.VisibilityMembers})
	hub.SeedProfile(worker, social.Profile{ID: "winner", Visibility: social.VisibilityMembers, Cards: map[string]social.Card{"team": {DisplayName: "Worker"}}})
	t.Setenv("BASHY_CLOUDBOX_URL", hub.URL())
	t.Setenv("BASHY_FLEET_TOKEN", ownerToken)
	client := &boundary.Client{BaseURL: hub.URL(), Token: ownerToken, HTTP: hub.Master.Client()}
	raw, err := client.Do(t.Context(), "POST", "/api/v1/members", map[string]any{"email": worker, "circle": "work", "notify": false})
	if err != nil {
		t.Fatal(err)
	}
	var inv struct{ Invitation struct{ ID string } }
	if err := json.Unmarshal(raw, &inv); err != nil {
		t.Fatal(err)
	}
	client.Token = workerToken
	if _, err := client.Do(t.Context(), "POST", boundary.InvitationPath(inv.Invitation.ID), map[string]string{"circle": "team"}); err != nil {
		t.Fatal(err)
	}
	f.story.Status = todopkg.StatusSubmitted
	if _, err := todopkg.RepoStore(f.storyRoot).Save(f.story); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryDeliveryRequiresCompleteLatestMerge(t *testing.T) {
	b := &sprintBudget{Onboarding: &contractTerms{Repository: "sample/project", RepositoryID: 1, GithubID: 3}}
	for _, rows := range [][]deliveryRecord{nil, {{Story: "story", HeadSHA: "head", State: "merged"}}} {
		b.Deliveries = rows
		if err := requireMergedDelivery(b, "story"); err == nil || !strings.Contains(err.Error(), "job check") {
			t.Fatalf("incomplete delivery accepted: %v", err)
		}
	}
	b.Deliveries = []deliveryRecord{{Story: "story", TermsDigest: deliveryTermsDigest(b.Onboarding), RepositoryID: 1, PR: 2, AuthorID: 3, ForkID: 4, Base: "main", HeadSHA: strings.Repeat("a", 40), SeenAt: time.Now(), Attempt: 1, CheckResult: "passed", ReviewedSHA: strings.Repeat("a", 40), Reviewer: "owner", State: "merged", MergeCommit: strings.Repeat("b", 40)}}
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

func readyDelivery(t *testing.T) *sprintLinkStoryFixture {
	t.Helper()
	f, _, _ := budgetFixture(t)
	readyDeliveryMembers(t, f)
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
		s := findWeaveStory(q, 1)
		s.SpecRef = "contract.md"
		s.Budget.Bid = &sprintBid{By: "worker", Prices: map[string]int64{f.story.ID: 10000}}
		s.Budget.Onboarding = &contractTerms{By: "worker", Customer: "buyer", Account: "winner", Circle: "work", Spec: "contract.md", Repository: "fixture/project", RepositoryID: 10, Github: "worker", GithubID: 20, Deadline: time.Now().Add(time.Hour), Stories: map[string]string{f.story.ID: todopkg.StoryDigest(f.story)}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestDeliveryLedgerSerializesIntentAndKeepsAttempts(t *testing.T) {
	f := readyDelivery(t)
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
			_, se, err := f.run(t, "budget", "delivery", "intent", "1", f.story.ID, "--head", headA, "--reviewed", headA, "--reviewer", "manager")
			if err != nil {
				err = fmt.Errorf("%w %s", err, se)
			}
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		t.Logf("concurrent intent: %v", err)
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

func TestDeliveryLateSameHead(t *testing.T) {
	f := readyDelivery(t)
	id := f.story.ID
	h := strings.Repeat("a", 40)
	if err := dl(t, f, "observe", id, "7", strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
		findWeaveStory(q, 1).Budget.Onboarding.Deadline = time.Now().Add(-time.Minute)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := dl(t, f, "observe", id, "7", h); err != nil {
		t.Fatal(err)
	}
	if err := dl(t, f, "checks", id, "7", h, "--result", "passed"); err != nil {
		t.Fatal(err)
	}
	if err := dl(t, f, "preflight", id, "7", h); err == nil {
		t.Fatal("accepted late attempt")
	}
	if err := dl(t, f, "observe", id, "7", h, "--late-ok", "requested fix"); err != nil {
		t.Fatal(err)
	}
	v := budgetJSON(t, f, "budget", "show", "1")
	if len(v.Deliveries) != 4 || v.Deliveries[3].LateReason != "requested fix" || !v.Deliveries[3].SeenAt.Equal(v.Deliveries[1].SeenAt) {
		t.Fatal("late observation lost")
	}
	if err := dl(t, f, "preflight", id, "7", h); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryRecovery(t *testing.T) {
	for _, action := range []string{"outside", "intent"} {
		t.Run(action, func(t *testing.T) {
			f := readyDelivery(t)
			id, h := f.story.ID, strings.Repeat("a", 40)
			run := func(act string, args ...string) {
				t.Helper()
				if err := dl(t, f, act, id, "7", h, args...); err != nil {
					t.Fatal(err)
				}
			}
			run("observe")
			run("checks", "--result", "passed")
			if action == "outside" {
				run(action, "--pr", "7", "--reviewed", h, "--reviewer", "manager", "--merged-by", "30", "--merged-at", "2026-01-01T00:00:00Z", "--merge-commit", strings.Repeat("c", 40))
				b := secCard(t, f).Budget
				row, _, err := latestDelivery(b, id)
				if err != nil || !row.ExternalMerge || row.MergedBy != 30 || row.MergedAt == nil || requireMergedDelivery(b, id) != nil {
					t.Fatal("external merge not recorded")
				}
				return
			}
			run("intent", "--reviewed", h, "--reviewer", "manager")
			args := []string{"--repo-id", "10", "--pr", "7", "--base", "main", "--reason", "closed"}
			if dl(t, f, "abandon", id, "7", h, args...) == nil {
				t.Fatal("missing GitHub disposition allowed")
			}
			doc := `{"number":7,"state":"closed","merged":false,"user":{"id":20},"base":{"ref":"main","repo":{"id":10}}}`
			if dl(t, f, "abandon", id, "7", h, append(args, "--github-pr", strings.Replace(doc, "false", "true", 1))...) == nil {
				t.Fatal("abandoned a default branch merge")
			}
			run("abandon", append(args, "--github-pr", doc)...)
			b := secCard(t, f).Budget
			row, _, err := latestDelivery(b, id)
			if err != nil || row.AbandonReason != "closed" || row.AbandonedBy != "manager" || row.AbandonedAt == nil || requireMergedDelivery(b, id) == nil || requireAcceptedDelivery(b, id) == nil {
				t.Fatal("unsafe abandonment")
			}
			run("rebind", "--pr", "8", "--reason", "new work")
			if err := dl(t, f, "observe", id, "8", strings.Repeat("d", 40)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The contractor works on another computer and never opens the owner's board:
// a passed check of the approved pull request is what hands the story in.
func TestDeliveryChecksRecordSubmission(t *testing.T) {
	setStory := func(t *testing.T, f *sprintLinkStoryFixture, assignee string) {
		t.Helper()
		it := storyNow(t, f, f.story.ID)
		it.Assignee, it.Status, it.SubmittedBy, it.Submitted = assignee, todopkg.StatusTodo, "", nil
		if _, err := todopkg.RepoStore(f.storyRoot).Save(it); err != nil {
			t.Fatal(err)
		}
	}
	ready := func(t *testing.T) (*sprintLinkStoryFixture, string) {
		t.Helper()
		f := readyDelivery(t)
		if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
			findWeaveStory(q, 1).Budget.Contract = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		setStory(t, f, "")
		return f, f.story.ID
	}
	untouched := func(t *testing.T, f *sprintLinkStoryFixture, assignee string) {
		t.Helper()
		if it := storyNow(t, f, f.story.ID); it.Status != todopkg.StatusTodo || it.Assignee != assignee || it.SubmittedBy != "" || it.Submitted != nil {
			t.Fatalf("story changed: status=%s assignee=%q by=%q", it.Status, it.Assignee, it.SubmittedBy)
		}
		for _, c := range secCard(t, f).Thread {
			if c.Commit != "" {
				t.Fatalf("a submission was recorded: %+v", c)
			}
		}
	}
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	headA, headB := strings.Repeat("a", 40), strings.Repeat("b", 40)

	t.Run("to payment", func(t *testing.T) {
		f, id := ready(t)
		must(t, dl(t, f, "observe", id, "7", headA))
		untouched(t, f, "")
		must(t, dl(t, f, "checks", id, "7", headA, "--result", "passed"))
		row, _, err := latestDelivery(secCard(t, f).Budget, id)
		must(t, err)
		it := storyNow(t, f, id)
		if it.Status != todopkg.StatusSubmitted || it.Assignee != "worker" || it.SubmittedBy != "worker" || it.Submitted == nil || !it.Submitted.Equal(row.SeenAt) {
			t.Fatalf("not handed in: status=%s assignee=%q by=%q at=%v", it.Status, it.Assignee, it.SubmittedBy, it.Submitted)
		}
		submits := func() (n int, last weaveComment) {
			for _, c := range secCard(t, f).Thread {
				if c.submitsStory(id) && c.Commit != "" {
					n, last = n+1, c
				}
			}
			return
		}
		n, last := submits()
		if n != 1 || last.Commit != headA || last.Author != budgetOwner(secCard(t, f)) || !strings.Contains(last.Body, "GitHub ID 20") || !strings.Contains(last.Body, "pull request 7") {
			t.Fatalf("submission entry: %d %+v", n, last)
		}
		must(t, dl(t, f, "checks", id, "7", headA, "--result", "passed"))
		if n, _ := submits(); n != 1 {
			t.Fatalf("repeated check recorded %d submissions", n)
		}
		must(t, dl(t, f, "intent", id, "7", headA, "--reviewed", headA, "--reviewer", "manager"))
		must(t, dl(t, f, "merged", id, "7", headA, "--merge-commit", strings.Repeat("c", 40)))
		if _, se, err := f.run(t, "accept", "1", id, "--repo", f.storyRoot, "--no-rating", "-m", "checks pass"); err != nil {
			t.Fatalf("accept: %v %s", err, se)
		}
		if _, se, err := f.run(t, "budget", "paid", "1", id, "--venue", "test", "--ref", "T-1"); err != nil {
			t.Fatalf("paid: %v %s", err, se)
		}
	})
	t.Run("new commit needs a new check", func(t *testing.T) {
		f, id := ready(t)
		must(t, dl(t, f, "observe", id, "7", headA))
		must(t, dl(t, f, "checks", id, "7", headA, "--result", "passed"))
		must(t, dl(t, f, "observe", id, "7", headB))
		for _, h := range []string{headA, headB} {
			if dl(t, f, "intent", id, "7", h, "--reviewed", h, "--reviewer", "manager") == nil {
				t.Fatalf("approved %s without a check of the new commit", h)
			}
		}
		if dl(t, f, "checks", id, "7", headA, "--result", "passed") == nil {
			t.Fatal("checked a replaced commit")
		}
		must(t, dl(t, f, "checks", id, "7", headB, "--result", "failed"))
		if dl(t, f, "intent", id, "7", headB, "--reviewed", headB, "--reviewer", "manager") == nil {
			t.Fatal("approved failed checks")
		}
		must(t, dl(t, f, "checks", id, "7", headB, "--result", "passed"))
		must(t, dl(t, f, "intent", id, "7", headB, "--reviewed", headB, "--reviewer", "manager"))
	})
	t.Run("refused", func(t *testing.T) {
		f, id := ready(t)
		if dl(t, f, "checks", id, "7", headA, "--result", "passed") == nil {
			t.Fatal("checked a pull request nobody observed")
		}
		if dl(t, f, "observe", id, "7", headA, "--author-id", "21") == nil {
			t.Fatal("observed another author")
		}
		must(t, dl(t, f, "observe", id, "7", headA))
		if dl(t, f, "checks", id, "7", headB, "--result", "passed") == nil {
			t.Fatal("checked another commit")
		}
		must(t, dl(t, f, "checks", id, "7", headA, "--result", "failed"))
		untouched(t, f, "")
		setStory(t, f, "someone")
		if dl(t, f, "checks", id, "7", headA, "--result", "passed") == nil {
			t.Fatal("handed in a story another person holds")
		}
		untouched(t, f, "someone")
		setStory(t, f, "")
		t.Setenv("WEAVE_CONDUCTOR", "worker")
		t.Setenv("BASHY_SPRINT_LEASE_TOKEN", "")
		if dl(t, f, "checks", id, "7", headA, "--result", "passed") == nil {
			t.Fatal("the contractor recorded the owner's check")
		}
		untouched(t, f, "")
	})
	t.Run("changed terms", func(t *testing.T) {
		f, id := ready(t)
		must(t, dl(t, f, "observe", id, "7", headA))
		must(t, withWeaveQueueLock(f.board, func(q *weaveQueue) error {
			findWeaveStory(q, 1).Budget.Onboarding.GithubID = 21
			return nil
		}))
		if dl(t, f, "checks", id, "7", headA, "--result", "passed") == nil {
			t.Fatal("handed in work of an account that is no longer approved")
		}
		untouched(t, f, "")
	})
}

func TestRecordCheckedDeliveryPreservesContractAndClosedStories(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
	}{
		{"changed task text", "story or spec differs from the award"},
		{"closed story", "is already closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := readyDelivery(t)
			if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
				s := findWeaveStory(q, 1)
				s.Budget.Contract = true
				story := *f.story
				if tc.name == "changed task text" {
					story.Body += "\nAdditional work."
				} else {
					story.Status = todopkg.StatusDone
				}
				before, threadLen := story, len(s.Thread)
				row := deliveryRecord{RepositoryID: 10, AuthorID: 20, HeadSHA: strings.Repeat("a", 40), SeenAt: time.Now()}
				err := recordCheckedDelivery(s, &story, f.storyRoot, row)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					return fmt.Errorf("checked delivery returned %v, want %q", err, tc.want)
				}
				if story.Status != before.Status || story.Assignee != before.Assignee || story.Submitted != before.Submitted || len(s.Thread) != threadLen {
					return fmt.Errorf("refused delivery changed the story or submission history")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
