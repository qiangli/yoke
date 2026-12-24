package weave

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/boundary"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/social"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// Sprint 926 S1 (A14): one test per rule of bashy/shapeware/paid-work/CONTRACT.md.

func budgetFixture(t *testing.T) (*sprintLinkStoryFixture, string, string) {
	t.Helper()
	f := newSprintLinkStoryFixture(t, false)
	second := addSprintStory(t, f, "second")
	third := addSprintStory(t, f, "third")
	if _, stderr, err := f.run(t, "budget", "set", "1", "--min", "400", "--max", "800"); err != nil {
		t.Fatalf("budget set: %v %s", err, stderr)
	}
	return f, second.ID, third.ID
}

func budgetJSON(t *testing.T, f *sprintLinkStoryFixture, args ...string) sprintBudgetView {
	t.Helper()
	out, stderr, err := f.run(t, append(args, "--json")...)
	if err != nil {
		t.Fatalf("%v: %v %s", args, err, stderr)
	}
	var v sprintBudgetView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("%v: not a budget view: %v %s", args, err, out)
	}
	return v
}

func acceptStory(t *testing.T, f *sprintLinkStoryFixture, id string) {
	t.Helper()
	if _, stderr, err := f.run(t, "claim", "1", id, "--repo", f.storyRoot, "--as", "worker"); err != nil {
		t.Fatalf("claim: %v %s", err, stderr)
	}
	if _, stderr, err := f.run(t, "submit", "1", id, "--repo", f.storyRoot, "--as", "worker", "-m", "check passes"); err != nil {
		t.Fatalf("submit: %v %s", err, stderr)
	}
	if _, stderr, err := f.run(t, "accept", "1", id, "--repo", f.storyRoot, "--no-rating"); err != nil {
		t.Fatalf("accept: %v %s", err, stderr)
	}
}

// Equal shares by default, a percentage override per story, 0 = unpaid; the
// accepted bid fixes prices that never add up to more than the bid.
func TestSprintBudgetPricesFollowBid(t *testing.T) {
	f, second, third := budgetFixture(t)
	if _, stderr, err := f.run(t, "budget", "weight", "1", third, "0", "--repo", f.storyRoot); err != nil {
		t.Fatalf("weight: %v %s", err, stderr)
	}
	if _, stderr, err := f.run(t, "budget", "weight", "1", second, "120", "--repo", f.storyRoot); err == nil {
		t.Fatalf("a weight over 100 must be refused: %s", stderr)
	}
	v := budgetJSON(t, f, "budget", "bid", "1", "--by", "bidder", "--amount", "601", "--venue", "freelancer", "--ref", "b-1")
	var sum int64
	for _, st := range v.Stories {
		sum += st.PriceCents
		if st.Story == third && st.PriceCents != 0 {
			t.Fatalf("a story with weight 0 is not paid: %+v", st)
		}
		if st.Story == f.story.ID && st.PriceCents != 30050 {
			t.Fatalf("equal share of 601.00 between two paid stories: %+v", st)
		}
	}
	if sum > 60100 || v.Bid == nil || v.Bid.AmountCent != 60100 {
		t.Fatalf("prices %d exceed the bid: %+v", sum, v)
	}
	if v.CommittedCents != 30050 || v.RemainingCents != 60100-30050 {
		t.Fatalf("committed counts the claimed story only: %+v", v)
	}
	if _, stderr, err := f.run(t, "budget", "weight", "1", second, "10", "--repo", f.storyRoot); err == nil || !strings.Contains(stderr, "fixed") {
		t.Fatalf("weights are fixed once a bid is accepted: %v %s", err, stderr)
	}
	if _, stderr, err := f.run(t, "budget", "bid", "1", "--by", "other", "--amount", "500", "--venue", "freelancer"); err == nil || !strings.Contains(stderr, "one bid") {
		t.Fatalf("a second bid must be refused: %v %s", err, stderr)
	}
}

func TestSprintBudgetRefusesBidOutsideRange(t *testing.T) {
	f, _, _ := budgetFixture(t)
	for _, amount := range []string{"399.99", "800.01"} {
		_, stderr, err := f.run(t, "budget", "bid", "1", "--by", "bidder", "--amount", amount, "--venue", "freelancer")
		if err == nil || !strings.Contains(stderr, "outside the range") || !strings.Contains(stderr, "bashy sprint budget set 1") {
			t.Fatalf("bid %s: want refusal naming the range and the fix: %v %s", amount, err, stderr)
		}
	}
	v := budgetJSON(t, f, "budget", "show", "1")
	if v.Bid != nil {
		t.Fatalf("a refused bid must leave no bid: %+v", v)
	}
}

// A claim before the owner approved (the manager accepted) is refused and
// says why; after acceptance only the assignee may claim.
func TestSprintBudgetClaimRefusedBeforeAcceptance(t *testing.T) {
	f, _, _ := budgetFixture(t)
	budgetJSON(t, f, "budget", "bid", "1", "--by", "worker", "--amount", "600", "--venue", "directory")
	_, stderr, err := f.run(t, "budget", "claim", "1", f.story.ID, "--as", "worker", "--repo", f.storyRoot)
	if err == nil || !strings.Contains(stderr, "not accepted") || !strings.Contains(stderr, "bashy sprint accept 1") {
		t.Fatalf("claim before acceptance: %v %s", err, stderr)
	}
	acceptStory(t, f, f.story.ID)
	if _, stderr, err := f.run(t, "budget", "claim", "1", f.story.ID, "--as", "agent-a", "--repo", f.storyRoot); err == nil || !strings.Contains(stderr, "only its assignee") {
		t.Fatalf("claim by another person: %v %s", err, stderr)
	}
	v := budgetJSON(t, f, "budget", "claim", "1", f.story.ID, "--as", "worker", "--repo", f.storyRoot)
	for _, st := range v.Stories {
		if st.Story == f.story.ID && !st.Claimed {
			t.Fatalf("claim not recorded: %+v", st)
		}
	}
}

// A story is paid once; a replayed payment is refused and the ledger holds
// one paid row with the venue.
func TestSprintBudgetPaidOnce(t *testing.T) {
	f, _, _ := budgetFixture(t)
	budgetJSON(t, f, "budget", "bid", "1", "--by", "worker", "--amount", "600", "--venue", "freelancer")
	if _, stderr, err := f.run(t, "budget", "paid", "1", f.story.ID, "--venue", "freelancer", "--ref", "m-1", "--repo", f.storyRoot); err == nil || !strings.Contains(stderr, "not accepted") {
		t.Fatalf("payment before acceptance: %v %s", err, stderr)
	}
	acceptStory(t, f, f.story.ID)
	v := budgetJSON(t, f, "budget", "paid", "1", f.story.ID, "--venue", "freelancer", "--ref", "m-1", "--repo", f.storyRoot)
	if v.PaidCents != 20000 { // three stories, equal shares of 600
		t.Fatalf("paid total: %+v", v)
	}
	if _, stderr, err := f.run(t, "budget", "paid", "1", f.story.ID, "--venue", "paypal", "--ref", "p-2", "--repo", f.storyRoot); err == nil || !strings.Contains(stderr, "paid once") {
		t.Fatalf("second payment: %v %s", err, stderr)
	}
	rows, err := readSprintPayments(1)
	if err != nil || len(rows) != 1 || rows[0].Kind != "paid" || rows[0].Venue != "freelancer" || rows[0].VenueRef != "m-1" || rows[0].Who != "worker" || rows[0].AcceptedAt.IsZero() {
		t.Fatalf("ledger: %v %+v", err, rows)
	}
}

func TestSprintBudgetOwnerOnly(t *testing.T) {
	f, _, _ := budgetFixture(t)
	t.Setenv("WEAVE_CONDUCTOR", "worker")
	_, stderr, err := f.run(t, "budget", "bid", "1", "--by", "worker", "--amount", "600", "--venue", "freelancer")
	if err == nil || !strings.Contains(stderr, "only the budget owner") {
		t.Fatalf("a non-manager accepted a bid: %v %s", err, stderr)
	}
	if _, stderr, err := f.run(t, "budget", "set", "1", "--min", "1", "--max", "2"); err == nil {
		t.Fatalf("a non-manager changed the range: %s", stderr)
	}
}

// No amount reaches the committed todo store or the card thread.
func TestSprintBudgetKeepsAmountsOutOfCommittedFiles(t *testing.T) {
	f, _, _ := budgetFixture(t)
	// Use 7-digit amounts so random hex UUID/ID substrings never collide,
	// while keeping plain substring matching (catches forms like 7391846c).
	budgetJSON(t, f, "budget", "set", "1", "--min", "4719283", "--max", "8941273")
	budgetJSON(t, f, "budget", "bid", "1", "--by", "worker", "--amount", "7391846.34", "--venue", "freelancer")
	acceptStory(t, f, f.story.ID)
	budgetJSON(t, f, "budget", "claim", "1", f.story.ID, "--as", "worker", "--repo", f.storyRoot)
	budgetJSON(t, f, "budget", "paid", "1", f.story.ID, "--venue", "freelancer", "--ref", "m-9", "--repo", f.storyRoot)
	err := filepath.Walk(f.storyRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, amount := range []string{"7391846", "3695923.17", "369592317", "739184634", "4719283", "8941273"} {
			if strings.Contains(string(data), amount) {
				t.Errorf("committed file %s carries amount %s", path, amount)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	q, err := loadWeaveQueue(f.board)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range findWeaveStory(q, 1).Thread {
		if strings.Contains(c.Body, "7391846") || strings.Contains(c.Body, "3695923") {
			t.Errorf("card thread carries an amount: %s", c.Body)
		}
	}
}

func TestSprintBudgetPreflight(t *testing.T) {
	f, _, _ := budgetFixture(t)
	bid := []string{"budget", "bid", "1", "--by", "worker", "--amount", "600", "--venue", "freelancer", "--ref", "award-7"}
	if v := budgetJSON(t, f, append(bid, "--dry-run")...); v.Bid != nil {
		t.Fatal("preflight wrote a bid")
	}
	if _, _, err := f.run(t, "budget", "bid", "1", "--by", "worker", "--amount", "999", "--venue", "freelancer", "--dry-run"); err == nil {
		t.Fatal("out-of-range preflight passed")
	}
	budgetJSON(t, f, "budget", "set", "1", "--min", "400", "--max", "800", "--currency", "EUR")
	if _, _, err := f.run(t, append(bid, "--dry-run")...); err == nil {
		t.Fatal("currency mismatch passed")
	}
	budgetJSON(t, f, "budget", "set", "1", "--min", "400", "--max", "800")
	first := budgetJSON(t, f, bid...)
	retry := budgetJSON(t, f, bid...)
	if first.Bid == nil || retry.Bid == nil || !first.Bid.AcceptedAt.Equal(retry.Bid.AcceptedAt) {
		t.Fatal("retry rewrote bid")
	}
	bid[4] = "agent-a"
	if _, _, err := f.run(t, bid...); err == nil {
		t.Fatal("award reference reused with a different agent")
	}
}

func TestSprintContractAuthority(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	hub := cloudboxfake.New(t)
	const buyer, worker = "buyer@" + "example.invalid", "worker@" + "example.invalid"
	ownerToken, workerToken := hub.AddOwner(buyer), hub.AddOwner(worker)
	hub.SeedProfile(buyer, social.Profile{ID: "buyer", Visibility: social.VisibilityMembers})
	hub.SeedProfile(worker, social.Profile{ID: "winner", Visibility: social.VisibilityMembers, Cards: map[string]social.Card{"team": {DisplayName: "Worker"}}})
	t.Setenv("BASHY_CLOUDBOX_URL", hub.URL())
	t.Setenv("BASHY_FLEET_TOKEN", ownerToken)
	t.Setenv("BASHY_AGENT", "")
	t.Setenv("BASHY_SPRINT_ENFORCE", "must")
	t.Setenv(sprintLeaseTokenEnv, "")
	run := func(ok bool, args ...string) {
		t.Helper()
		_, stderr, err := f.run(t, args...)
		if (err == nil) != ok {
			t.Fatalf("%v: success wanted %v: %v %s", args, ok, err, stderr)
		}
	}
	edit := func(change func(*weaveStory)) {
		t.Helper()
		if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error { change(findWeaveStory(q, 1)); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	edit(func(s *weaveStory) {
		s.Reviewer = "manager"
		s.Lease = &weaveStoryLease{Holder: "worker", At: f.now, TokenHash: sprintLeaseTokenHash("worker-token")}
		s.Thread = nil
	})
	set := []string{"budget", "set", "1", "--min", "400", "--max", "800", "--contract"}
	bid := []string{"budget", "bid", "1", "--by", "worker", "--amount", "600", "--venue", "freelancer"}
	t.Setenv("WEAVE_CONDUCTOR", "worker")
	run(false, set...)
	t.Setenv("WEAVE_CONDUCTOR", "manager")
	run(true, set...)
	run(false, bid...) // No spec.
	edit(func(s *weaveStory) { s.SpecRef = "contract.md" })
	t.Setenv("WEAVE_CONDUCTOR", "worker")
	run(false, "budget", "weight", "1", f.story.ID, "20", "--repo", f.storyRoot)
	run(false, bid...)
	t.Setenv("WEAVE_CONDUCTOR", "manager")
	run(true, bid...)
	claim := []string{"claim", "1", f.story.ID, "--repo", f.storyRoot, "--as", "worker", "--force"}
	submit := []string{"submit", "1", f.story.ID, "--repo", f.storyRoot, "--as", "worker", "-m", "delivery revision"}
	accept := []string{"accept", "1", f.story.ID, "--repo", f.storyRoot, "--no-rating", "-m", "approved after checking the owner tests"}
	paid := []string{"budget", "paid", "1", f.story.ID, "--repo", f.storyRoot, "--venue", "freelancer", "--ref", "receipt"}
	onboard := []string{"budget", "onboard", "1", "--by", "worker", "--account", "winner", "--customer", "buyer", "--circle", "work", "--app", "starter", "--checks", "test", "--deadline", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "--github", "worker", "--repository", "org/app"}
	t.Setenv("WEAVE_CONDUCTOR", "worker")
	run(false, claim...)
	run(false, submit...)
	run(false, onboard...)
	t.Setenv("WEAVE_CONDUCTOR", "manager")
	run(false, onboard...) // Profile IDs alone convey no work-circle membership.
	member := func(token string) *boundary.Client {
		return &boundary.Client{BaseURL: hub.URL(), Token: token, HTTP: hub.Master.Client()}
	}
	raw, err := member(ownerToken).Do(t.Context(), "POST", "/api/v1/members", map[string]any{"email": worker, "circle": "work", "notify": false})
	if err != nil {
		t.Fatal(err)
	}
	var inv struct{ Invitation struct{ ID string } }
	if err := json.Unmarshal(raw, &inv); err != nil {
		t.Fatal(err)
	}
	run(false, onboard...) // A pending invitation is insufficient.
	if _, err := member(workerToken).Do(t.Context(), "POST", boundary.InvitationPath(inv.Invitation.ID), map[string]string{"circle": "team"}); err != nil {
		t.Fatal(err)
	}
	run(false, append(onboard[:len(onboard)-2:len(onboard)-2], "--repository", "org/../other")...)
	run(true, onboard...)
	run(true, onboard...)
	onboard[6] = "loser"
	run(false, onboard...)
	run(false, accept...)
	t.Setenv("WEAVE_CONDUCTOR", "agent-a")
	run(false, claim...) // --as cannot impersonate the winner.
	claim[6] = "agent-a"
	run(false, claim...)
	claim[6] = "worker"
	t.Setenv("WEAVE_CONDUCTOR", "worker")
	run(false, claim...) // Winning seat with a different signed-in account.
	t.Setenv("BASHY_FLEET_TOKEN", workerToken)
	run(true, claim...)
	t.Setenv("BASHY_FLEET_TOKEN", ownerToken)
	run(false, submit...)
	if err := ClaimShapeSubmissionStory(todopkg.RepoStore(f.storyRoot), f.story.ID, "worker"); err == nil {
		t.Fatal("owner impersonated worker on a held story")
	}
	t.Setenv("BASHY_FLEET_TOKEN", workerToken)
	run(true, submit...)
	t.Setenv(sprintLeaseTokenEnv, "worker-token")
	run(false, accept...)
	run(false, append(accept, "--override", "--reason", "manager")...)
	t.Setenv(sprintLeaseTokenEnv, "")
	t.Setenv("WEAVE_CONDUCTOR", "manager")
	run(false, accept...) // Supervisor holding the wrong account.
	t.Setenv("BASHY_FLEET_TOKEN", ownerToken)
	run(false, accept...) // A designated reviewer still requires independent review.
	approveFixtureStory(t, f.story.ID)
	run(false, accept[:6]...)
	run(true, accept...)
	run(true, append(paid, "--dry-run")...)
	if rows, err := readSprintPayments(1); err != nil || len(rows) != 0 {
		t.Fatalf("preflight changed ledger: %v %v", rows, err)
	}
	t.Setenv("WEAVE_CONDUCTOR", "worker")
	run(false, paid...)
	t.Setenv("BASHY_FLEET_TOKEN", workerToken)
	run(true, "budget", "claim", "1", f.story.ID, "--repo", f.storyRoot, "--as", "worker")
	t.Setenv("WEAVE_CONDUCTOR", "manager")
	run(false, paid...)
	t.Setenv("BASHY_FLEET_TOKEN", ownerToken)
	run(true, paid...)
	run(false, paid...)
}
