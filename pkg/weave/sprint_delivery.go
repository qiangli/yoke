package weave

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

// A row is a complete snapshot of an attempt. Transitions append a new row;
// older observations and decisions remain on the owner's host for audit.
type deliveryRecord struct {
	Story         string     `json:"story"`
	TermsDigest   string     `json:"terms_digest"`
	RepositoryID  int64      `json:"repository_id"`
	PR            int64      `json:"pr"`
	AuthorID      int64      `json:"author_id"`
	ForkID        int64      `json:"fork_id"`
	BaseSHA       string     `json:"base_sha,omitempty"`
	ExternalMerge bool       `json:"external_merge,omitempty"`
	MergedBy      int64      `json:"merged_by,omitempty"`
	MergedAt      *time.Time `json:"merged_at,omitempty"`
	AbandonedBy   string     `json:"abandoned_by,omitempty"`
	AbandonedAt   *time.Time `json:"abandoned_at,omitempty"`
	AbandonReason string     `json:"abandon_reason,omitempty"`
	Disposition   string     `json:"disposition,omitempty"`
	Base          string     `json:"base"`
	HeadSHA       string     `json:"head_sha"`
	SeenAt        time.Time  `json:"seen_at"`
	Attempt       int        `json:"attempt"`
	CheckResult   string     `json:"check_result"`
	CheckDetail   string     `json:"check_detail,omitempty"`
	ReviewedSHA   string     `json:"reviewed_sha,omitempty"`
	Reviewer      string     `json:"reviewer,omitempty"`
	LateReason    string     `json:"late_reason,omitempty"`
	RebindReason  string     `json:"rebind_reason,omitempty"`
	State         string     `json:"state"`
	MergeCommit   string     `json:"merge_commit,omitempty"`
	AcceptedAt    time.Time  `json:"accepted_at,omitempty"`
}

var objectID = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
var termsID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func deliveryTermsDigest(t *contractTerms) string {
	data, _ := json.Marshal(t)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validateDelivery(r deliveryRecord) error {
	if r.Story == "" || !termsID.MatchString(r.TermsDigest) || r.RepositoryID <= 0 || r.PR <= 0 || r.AuthorID <= 0 || r.ForkID <= 0 || r.Base == "" || !objectID.MatchString(r.HeadSHA) || r.SeenAt.IsZero() || r.Attempt <= 0 {
		return fmt.Errorf("incomplete delivery record; run paid-work job check")
	}
	if r.ExternalMerge && (r.MergedBy <= 0 || r.MergedAt == nil || r.MergedAt.IsZero() || (r.State != "merged" && r.State != "accepted")) {
		return fmt.Errorf("incomplete external merge")
	}
	if r.State == "abandoned" && (r.AbandonedBy == "" || r.AbandonedAt == nil || strings.TrimSpace(r.AbandonReason) == "" || r.Disposition == "") {
		return fmt.Errorf("incomplete abandonment")
	}
	if r.State != "abandoned" && r.State != "observed" && r.State != "rebound" && r.State != "checked" && r.State != "intent" && r.State != "merged" && r.State != "accepted" {
		return fmt.Errorf("invalid delivery state; run paid-work job check")
	}
	if r.State != "observed" && r.State != "rebound" && r.CheckResult == "" {
		return fmt.Errorf("missing delivery check result; run paid-work job check")
	}
	if (r.State == "intent" || r.State == "merged" || r.State == "accepted") && r.CheckResult != "passed" {
		return fmt.Errorf("delivery checks did not pass; run paid-work job check")
	}
	if (r.State == "intent" || r.State == "merged" || r.State == "accepted") && (r.ReviewedSHA != r.HeadSHA || r.Reviewer == "") {
		return fmt.Errorf("missing owner review of exact head")
	}
	if (r.State == "merged" || r.State == "accepted") && !objectID.MatchString(r.MergeCommit) {
		return fmt.Errorf("missing verified merge commit; run paid-work job check")
	}
	if r.State == "accepted" && r.AcceptedAt.IsZero() {
		return fmt.Errorf("missing delivery acceptance time; run paid-work job check")
	}
	return nil
}

func latestDelivery(b *sprintBudget, story string) (deliveryRecord, bool, error) {
	var latest deliveryRecord
	found := false
	for _, row := range b.Deliveries {
		if err := validateDelivery(row); err != nil {
			return deliveryRecord{}, false, err
		}
		if row.Story == story {
			latest, found = row, true
		}
	}
	return latest, found, nil
}

// Called only while the host board lock is held. Historical rows reserve both
// identities, including rows from an earlier sprint and from a rebound PR.
func deliveryIdentityAvailable(q *weaveQueue, sprint int64, story string, repoID, pr int64, merge string) error {
	for _, other := range q.Stories {
		if other == nil || other.Budget == nil {
			continue
		}
		for _, row := range other.Budget.Deliveries {
			if other.ID == sprint && row.Story == story {
				continue
			}
			if row.RepositoryID == repoID && row.PR == pr {
				return fmt.Errorf("PR already serves another story")
			}
			if merge != "" && row.MergeCommit == merge {
				return fmt.Errorf("merge commit already serves another story")
			}
		}
	}
	return nil
}

func deliveryIntentPreflight(c *cobra.Command, s *weaveStory, it *issue.Issue, root string, prev deliveryRecord) error {
	held := strings.TrimSpace(it.Assignee)
	if err := checkContractStory(s, it, held, false); err != nil {
		return err
	}
	if held == "" || strings.EqualFold(held, budgetOwner(s)) || it.Status != todopkg.StatusSubmitted {
		return fmt.Errorf("winning contractor must be the submitted story assignee")
	}
	if prev.SeenAt.After(s.Budget.Onboarding.Deadline) && prev.LateReason == "" {
		return fmt.Errorf("PR first observation was after deadline")
	}
	if err := s.Budget.Onboarding.verifyMembers(c.Context()); err != nil {
		return err
	}
	remoteBinding, err := circleAcceptance(c, s.PoolLease, it.ID, held, "verified PR merge", false)
	if err != nil {
		return err
	}
	if sprintReviewRequired(s) {
		if _, waived := sprintReviewWaiver(s, it.ID); !waived {
			if err := requireSprintReviewer(s, it.ID, held, remoteBinding); err != nil {
				return err
			}
		}
	}
	if err := preflightAttachedStoryClaims(s, s.ID, it.ID, false); err != nil {
		return err
	}
	if runs := storyUndisposedRuns(s, root, it.ID, it.Weave); len(runs) != 0 {
		return fmt.Errorf("linked runs still hold unsettled work")
	}
	return preflightStoryClaimLedger()
}

// recordCheckedDelivery hands the story in for the winning bidder. The bidder
// may work on another computer, so the owner's own record of the approved
// GitHub account, the pull request and the checked commit is the submission.
// Called under the board lock, only for a passed check of the latest head.
func recordCheckedDelivery(s *weaveStory, it *issue.Issue, root string, row deliveryRecord) error {
	b := s.Budget
	if b.Bid == nil || b.Bid.By == "" {
		return nil // no award yet: intent refuses this delivery
	}
	who := b.Bid.By
	if row.RepositoryID != b.Onboarding.RepositoryID || row.AuthorID != b.Onboarding.GithubID {
		return fmt.Errorf("GitHub IDs differ from approved job terms")
	}
	if err := checkContractStory(s, it, who, false); err != nil {
		return err
	}
	if todopkg.IsClosed(it.Status) {
		return fmt.Errorf("story %s is already closed", it.ID)
	}
	if held := strings.TrimSpace(it.Assignee); held != "" && !strings.EqualFold(held, who) {
		return fmt.Errorf("story %s is held by %s, not by the winning bidder %s; free it before checking the delivery", it.ID, held, who)
	}
	if it.Assignee != who || it.Status != todopkg.StatusSubmitted || !strings.EqualFold(it.SubmittedBy, who) || it.Submitted == nil {
		seen := row.SeenAt
		it.Assignee, it.Status, it.SubmittedBy, it.Submitted = who, todopkg.StatusSubmitted, who, &seen
		if _, err := todopkg.RepoStore(root).Save(it); err != nil {
			return fmt.Errorf("saving story %s as submitted: %w; run paid-work job check again", it.ID, err)
		}
	}
	if err := releaseStoryClaim(s.ID, it.ID, who); err != nil {
		return err
	}
	for i := len(s.Thread) - 1; i >= 0; i-- {
		if c := s.Thread[i]; c.submitsStory(it.ID) {
			if c.Commit == row.HeadSHA {
				return nil
			}
			break
		}
	}
	weaveStoryAppendEntry(s, weaveComment{
		Author: budgetOwner(s), Kind: kindSubmit, StoryID: it.ID, Commit: row.HeadSHA,
		Body: fmt.Sprintf("%s delivered story %s: pull request %d by GitHub ID %d from fork %d to repository %d, commit %s, checks passed",
			who, shortSprintStoryID(it.ID), row.PR, row.AuthorID, row.ForkID, row.RepositoryID, row.HeadSHA),
	})
	return nil
}

func requireMergedDelivery(b *sprintBudget, story string) error {
	if b == nil || b.Onboarding == nil || b.Onboarding.Repository == "" {
		return nil
	}
	r, ok, err := latestDelivery(b, story)
	if err != nil {
		return err
	}
	if !ok || (r.State != "merged" && r.State != "accepted") || r.TermsDigest != deliveryTermsDigest(b.Onboarding) || r.RepositoryID != b.Onboarding.RepositoryID || r.AuthorID != b.Onboarding.GithubID {
		return fmt.Errorf("repository delivery has no verified merge; run paid-work job check SPRINT %s --pr N", story)
	}
	return nil
}

func requireAcceptedDelivery(b *sprintBudget, story string) error {
	if err := requireMergedDelivery(b, story); err != nil {
		return err
	}
	if b == nil || b.Onboarding == nil || b.Onboarding.Repository == "" {
		return nil
	}
	r, ok, err := latestDelivery(b, story)
	if err != nil {
		return err
	}
	if !ok || r.State != "accepted" || r.AcceptedAt.IsZero() || !r.AcceptedAt.Equal(b.Accepted[story]) {
		return fmt.Errorf("missing accepted merge record; run paid-work job check SPRINT %s --pr N", story)
	}
	return nil
}

func appendDeliveryAccepted(b *sprintBudget, story string, when time.Time) error {
	if b == nil || b.Onboarding == nil || b.Onboarding.Repository == "" {
		return nil
	}
	r, ok, err := latestDelivery(b, story)
	if err != nil {
		return err
	}
	if !ok || r.State != "merged" {
		if ok && r.State == "accepted" {
			return nil
		}
		return fmt.Errorf("no verified merge intent; run paid-work job check")
	}
	r.State, r.AcceptedAt = "accepted", when
	b.Deliveries = append(b.Deliveries, r)
	return nil
}

// The owner command supplies the GitHub response. Recheck it against the
// current intent under the board lock and retain only the disposition.
func closedDeliveryPR(doc string, prev deliveryRecord) string {
	var p struct {
		Number int64
		State  string
		Merged *bool
		User   struct{ ID int64 }
		Base   struct {
			Ref  string
			Repo struct{ ID int64 }
		}
	}
	if json.Unmarshal([]byte(doc), &p) != nil || p.State != "closed" || p.Merged == nil || p.Base.Ref == "" || p.Number != prev.PR || p.User.ID != prev.AuthorID || p.Base.Repo.ID != prev.RepositoryID {
		return ""
	}
	if !*p.Merged {
		return "closed"
	}
	if p.Base.Ref != prev.Base {
		return "merged-elsewhere"
	}
	return ""
}

func newSprintBudgetDeliveryCmd() *cobra.Command {
	var flags weaveOutputFlags
	var repoID, pr, authorID, forkID int64
	var mergedBy int64
	var mergedAt, baseSHA, githubPR string
	var base, head, result, detail, merge, reviewed, reviewer, lateOK, reason string
	cmd := &cobra.Command{Use: "delivery", Short: "Owner-only repository delivery ledger"}
	for _, action := range []string{"observe", "checks", "intent", "merged", "accepted", "rebind", "preflight", "outside", "abandon"} {
		action := action
		sub := &cobra.Command{Use: action + " <sprint> <story>", Args: cobra.ExactArgs(2), RunE: func(c *cobra.Command, args []string) error {
			id, err := sprintArg(c, flags.mode(), "sprint budget delivery", args[0])
			if err != nil {
				return err
			}
			return mutateBudgetQueue(c, &flags, "sprint budget delivery", id, func(q *weaveQueue, s *weaveStory) (string, error) {
				if err := requireBudgetOwner(s, "sprint budget delivery"); err != nil {
					return "", err
				}
				b := s.Budget
				if b == nil || b.Onboarding == nil || b.Onboarding.Repository == "" {
					return "", fmt.Errorf("no approved repository")
				}
				root, it, err := resolveSprintStoryFor(s, "", args[1])
				if err != nil {
					return "", err
				}
				if b.Onboarding.Stories[it.ID] == "" {
					return "", fmt.Errorf("story is not in the approved job")
				}
				prev, found, err := latestDelivery(b, it.ID)
				if err != nil {
					return "", err
				}
				switch action {
				case "preflight":
					if !found {
						return "", fmt.Errorf("no observed PR")
					}
					if err := deliveryIntentPreflight(c, s, it, root, prev); err != nil {
						return "", err
					}
					return "delivery acceptance preflight passed", nil
				case "observe":
					if repoID <= 0 || pr <= 0 || authorID <= 0 || forkID <= 0 || base == "" || !objectID.MatchString(head) {
						return "", fmt.Errorf("incomplete GitHub observation")
					}
					if repoID != b.Onboarding.RepositoryID || authorID != b.Onboarding.GithubID {
						return "", fmt.Errorf("GitHub IDs differ from approved job terms")
					}
					lateOK = strings.TrimSpace(lateOK)
					if baseSHA != "" && !objectID.MatchString(baseSHA) {
						return "", fmt.Errorf("invalid base SHA")
					}
					if found && (prev.State == "merged" || prev.State == "abandoned") {
						return "", fmt.Errorf("cannot observe after merge or abandonment")
					}
					if found && prev.State == "accepted" {
						return "", fmt.Errorf("story already accepted")
					}
					if err := deliveryIdentityAvailable(q, s.ID, it.ID, repoID, pr, ""); err != nil {
						return "", err
					}
					if !found && !time.Now().Before(b.Onboarding.Deadline) && strings.TrimSpace(lateOK) == "" {
						return "", fmt.Errorf("PR first observed after deadline; supply --late-ok REASON")
					}
					if found && (prev.PR != pr || prev.State != "rebound" && (prev.RepositoryID != repoID || prev.AuthorID != authorID || prev.ForkID != forkID || prev.Base != base)) {
						return "", fmt.Errorf("PR identity changed; owner review required")
					}
					if found && prev.State != "rebound" && prev.HeadSHA == head {
						if (lateOK != "" && prev.LateReason == "" || baseSHA != "" && prev.BaseSHA != baseSHA) && (prev.State == "observed" || prev.State == "checked") {
							if prev.LateReason == "" {
								prev.LateReason = lateOK
							}
							if baseSHA != "" {
								prev.BaseSHA = baseSHA
							}
							b.Deliveries = append(b.Deliveries, prev)
						}
						return "delivery head already observed", nil
					}
					attempt := 1
					if found {
						attempt = prev.Attempt + 1
					}

					b.Deliveries = append(b.Deliveries, deliveryRecord{Story: it.ID, TermsDigest: deliveryTermsDigest(b.Onboarding), RepositoryID: repoID, PR: pr, AuthorID: authorID, ForkID: forkID, Base: base, BaseSHA: baseSHA, HeadSHA: head, SeenAt: time.Now().UTC(), Attempt: attempt, State: "observed", LateReason: lateOK, RebindReason: prev.RebindReason})
				case "abandon":
					disposition := closedDeliveryPR(githubPR, prev)
					if !found || prev.State != "intent" || prev.PR != pr || prev.HeadSHA != head || prev.RepositoryID != repoID || prev.Base != base || strings.TrimSpace(reason) == "" || disposition == "" {
						return "", fmt.Errorf("requires matching intent, closed PR evidence and reason")
					}
					now := time.Now().UTC()
					prev.State, prev.AbandonedBy, prev.AbandonedAt, prev.AbandonReason, prev.Disposition = "abandoned", budgetOwner(s), &now, reason, disposition
					b.Deliveries = append(b.Deliveries, prev)
				case "rebind":
					if !found || prev.State == "intent" || prev.State == "merged" || prev.State == "accepted" || strings.TrimSpace(reason) == "" || pr <= 0 || pr == prev.PR {
						return "", fmt.Errorf("rebind needs another PR and a reason before intent")
					}
					if err := deliveryIdentityAvailable(q, s.ID, "", prev.RepositoryID, pr, ""); err != nil {
						return "", err
					}
					prev = deliveryRecord{Story: prev.Story, TermsDigest: prev.TermsDigest, RepositoryID: prev.RepositoryID, AuthorID: prev.AuthorID, ForkID: prev.ForkID, Base: prev.Base, HeadSHA: prev.HeadSHA, Attempt: prev.Attempt, PR: pr, RebindReason: reason, State: "rebound"}
					prev.Attempt++
					prev.SeenAt = time.Now().UTC()
					b.Deliveries = append(b.Deliveries, prev)
				case "checks", "intent", "merged", "accepted", "outside":
					if !found || prev.HeadSHA != head {
						return "", fmt.Errorf("head changed; run paid-work job check")
					}
					next := prev
					switch action {
					case "checks":
						if prev.State != "observed" && prev.State != "checked" {
							return "", fmt.Errorf("approval already started")
						}
						if result != "passed" && result != "failed" {
							return "", fmt.Errorf("invalid check result")
						}
						next.CheckResult, next.CheckDetail, next.State = result, detail, "checked"
						if result == "passed" {
							if err := recordCheckedDelivery(s, it, root, next); err != nil {
								return "", err
							}
						}
					case "intent":
						if prev.State != "checked" || prev.CheckResult != "passed" {
							return "", fmt.Errorf("checks not passed; run paid-work job check")
						}
						if reviewed != head || reviewer != budgetOwner(s) {
							return "", fmt.Errorf("owner must review exact head SHA")
						}
						if err := deliveryIntentPreflight(c, s, it, root, prev); err != nil {
							return "", err
						}
						next.ReviewedSHA, next.Reviewer = reviewed, reviewer
						next.State = "intent"
					case "outside":
						when, e := time.Parse(time.RFC3339, mergedAt)
						if e != nil || when.IsZero() || mergedBy <= 0 || prev.State != "checked" || prev.CheckResult != "passed" || reviewed != head || reviewer != budgetOwner(s) || pr != prev.PR || !objectID.MatchString(merge) {
							return "", fmt.Errorf("external merge requires checked PR, review, merger and time")
						}
						if err := deliveryIntentPreflight(c, s, it, root, prev); err != nil {
							return "", err
						}
						if err := deliveryIdentityAvailable(q, s.ID, it.ID, prev.RepositoryID, prev.PR, merge); err != nil {
							return "", err
						}
						next.ReviewedSHA, next.Reviewer, next.State, next.MergeCommit = reviewed, reviewer, "merged", merge
						next.ExternalMerge, next.MergedBy, next.MergedAt = true, mergedBy, &when
					case "merged":
						if prev.State != "intent" || !objectID.MatchString(merge) {
							return "", fmt.Errorf("no merge intent or commit; owner review required")
						}
						if err := deliveryIdentityAvailable(q, s.ID, it.ID, prev.RepositoryID, prev.PR, merge); err != nil {
							return "", err
						}
						next.State, next.MergeCommit = "merged", merge
					case "accepted":
						if prev.State == "accepted" {
							return "delivery already accepted", nil
						}
						if prev.State != "merged" || b.Accepted[it.ID].IsZero() {
							return "", fmt.Errorf("story not accepted")
						}
						next.State, next.AcceptedAt = "accepted", b.Accepted[it.ID]
					}
					b.Deliveries = append(b.Deliveries, next)
				}
				return fmt.Sprintf("delivery %s", action), nil
			})
		}}
		sub.Flags().Int64Var(&repoID, "repo-id", 0, "GitHub repository ID")
		sub.Flags().Int64Var(&pr, "pr", 0, "pull request number")
		sub.Flags().Int64Var(&authorID, "author-id", 0, "GitHub author ID")
		sub.Flags().Int64Var(&forkID, "fork-id", 0, "GitHub fork ID")
		sub.Flags().StringVar(&base, "base", "", "default base branch")
		sub.Flags().StringVar(&head, "head", "", "exact head SHA")
		sub.Flags().StringVar(&result, "result", "", "check result")
		sub.Flags().StringVar(&detail, "detail", "", "check detail")
		sub.Flags().StringVar(&merge, "merge-commit", "", "verified merge commit")
		sub.Flags().StringVar(&reviewed, "reviewed", "", "exact owner-reviewed head")
		sub.Flags().StringVar(&reviewer, "reviewer", "", "reviewing owner")
		sub.Flags().StringVar(&lateOK, "late-ok", "", "owner reason for late first observation")
		sub.Flags().StringVar(&reason, "reason", "", "reason to rebind before intent")
		sub.Flags().StringVar(&baseSHA, "base-sha", "", "base commit for comparison")
		sub.Flags().StringVar(&githubPR, "github-pr", "", "closed GitHub pull request JSON")
		sub.Flags().Int64Var(&mergedBy, "merged-by", 0, "GitHub merger ID")
		sub.Flags().StringVar(&mergedAt, "merged-at", "", "GitHub merge timestamp")
		flags.attach(sub)
		cmd.AddCommand(sub)
	}
	return cmd
}
