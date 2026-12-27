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
