package weave

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func TestSprintBudgetManagerOnly(t *testing.T) {
	f, _, _ := budgetFixture(t)
	t.Setenv("WEAVE_CONDUCTOR", "worker")
	_, stderr, err := f.run(t, "budget", "bid", "1", "--by", "worker", "--amount", "600", "--venue", "freelancer")
	if err == nil || !strings.Contains(stderr, "only the sprint's manager") {
		t.Fatalf("a non-manager accepted a bid: %v %s", err, stderr)
	}
	if _, stderr, err := f.run(t, "budget", "set", "1", "--min", "1", "--max", "2"); err == nil {
		t.Fatalf("a non-manager changed the range: %s", stderr)
	}
}

// No amount reaches the committed todo store or the card thread.
func TestSprintBudgetKeepsAmountsOutOfCommittedFiles(t *testing.T) {
	f, _, _ := budgetFixture(t)
	budgetJSON(t, f, "budget", "bid", "1", "--by", "worker", "--amount", "612.34", "--venue", "freelancer")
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
		for _, amount := range []string{"612", "306.17", "30617", "61234", "400", "800"} {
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
		if strings.Contains(c.Body, "612") || strings.Contains(c.Body, "306") {
			t.Errorf("card thread carries an amount: %s", c.Body)
		}
	}
}
