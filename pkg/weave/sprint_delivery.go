package weave

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"time"

	"github.com/spf13/cobra"
)

// A row is a complete snapshot of an attempt. Transitions append a new row;
// older observations and decisions remain on the owner's host for audit.
type deliveryRecord struct {
	Story        string    `json:"story"`
	TermsDigest  string    `json:"terms_digest"`
	RepositoryID int64     `json:"repository_id"`
	PR           int64     `json:"pr"`
	AuthorID     int64     `json:"author_id"`
	ForkID       int64     `json:"fork_id"`
	Base         string    `json:"base"`
	HeadSHA      string    `json:"head_sha"`
	SeenAt       time.Time `json:"seen_at"`
	Attempt      int       `json:"attempt"`
	CheckResult  string    `json:"check_result"`
	CheckDetail  string    `json:"check_detail,omitempty"`
	State        string    `json:"state"`
	MergeCommit  string    `json:"merge_commit,omitempty"`
	AcceptedAt   time.Time `json:"accepted_at,omitempty"`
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
	if r.State != "observed" && r.State != "checked" && r.State != "intent" && r.State != "merged" && r.State != "accepted" {
		return fmt.Errorf("invalid delivery state; run paid-work job check")
	}
	if r.State != "observed" && r.CheckResult == "" {
		return fmt.Errorf("missing delivery check result; run paid-work job check")
	}
	if (r.State == "intent" || r.State == "merged" || r.State == "accepted") && r.CheckResult != "passed" {
		return fmt.Errorf("delivery checks did not pass; run paid-work job check")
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

func newSprintBudgetDeliveryCmd() *cobra.Command {
	var flags weaveOutputFlags
	var repoID, pr, authorID, forkID int64
	var base, head, result, detail, merge string
	cmd := &cobra.Command{Use: "delivery", Short: "Owner-only repository delivery ledger"}
	for _, action := range []string{"observe", "checks", "intent", "merged", "accepted"} {
		action := action
		sub := &cobra.Command{Use: action + " <sprint> <story>", Args: cobra.ExactArgs(2), RunE: func(c *cobra.Command, args []string) error {
			id, err := sprintArg(c, flags.mode(), "sprint budget delivery", args[0])
			if err != nil {
				return err
			}
			return mutateBudget(c, &flags, "sprint budget delivery", id, func(s *weaveStory) (string, error) {
				if err := requireBudgetOwner(s, "sprint budget delivery"); err != nil {
					return "", err
				}
				b := s.Budget
				if b == nil || b.Onboarding == nil || b.Onboarding.Repository == "" {
					return "", fmt.Errorf("no approved repository")
				}
				_, it, err := resolveSprintStoryFor(s, "", args[1])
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
				case "observe":
					if repoID <= 0 || pr <= 0 || authorID <= 0 || forkID <= 0 || base == "" || !objectID.MatchString(head) {
						return "", fmt.Errorf("incomplete GitHub observation")
					}
					if repoID != b.Onboarding.RepositoryID || authorID != b.Onboarding.GithubID {
						return "", fmt.Errorf("GitHub IDs differ from approved job terms")
					}
					if found && prev.State == "accepted" {
						return "", fmt.Errorf("story already accepted")
					}
					if found && (prev.RepositoryID != repoID || prev.PR != pr || prev.AuthorID != authorID || prev.ForkID != forkID || prev.Base != base) {
						return "", fmt.Errorf("PR identity changed; owner review required")
					}
					if found && prev.HeadSHA == head {
						return "delivery head already observed", nil
					}
					attempt := 1
					if found {
						attempt = prev.Attempt + 1
					}
					b.Deliveries = append(b.Deliveries, deliveryRecord{Story: it.ID, TermsDigest: deliveryTermsDigest(b.Onboarding), RepositoryID: repoID, PR: pr, AuthorID: authorID, ForkID: forkID, Base: base, HeadSHA: head, SeenAt: time.Now().UTC(), Attempt: attempt, State: "observed"})
				case "checks", "intent", "merged", "accepted":
					if !found || prev.HeadSHA != head {
						return "", fmt.Errorf("head changed; run paid-work job check")
					}
					next := prev
					switch action {
					case "checks":
						if prev.State == "intent" || prev.State == "merged" || prev.State == "accepted" {
							return "", fmt.Errorf("approval already started")
						}
						if result != "passed" && result != "failed" {
							return "", fmt.Errorf("invalid check result")
						}
						next.CheckResult, next.CheckDetail, next.State = result, detail, "checked"
					case "intent":
						if prev.State != "checked" || prev.CheckResult != "passed" {
							return "", fmt.Errorf("checks not passed; run paid-work job check")
						}
						next.State = "intent"
					case "merged":
						if prev.State != "intent" || !objectID.MatchString(merge) {
							return "", fmt.Errorf("no merge intent or commit; owner review required")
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
		flags.attach(sub)
		cmd.AddCommand(sub)
	}
	return cmd
}
