package weave

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/social"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

// The budget belongs to the owner's seat even when the contractor takes
// the management lease. Pin it on the first set, before the handoff.
func budgetOwner(s *weaveStory) string {
	if s.Budget != nil && s.Budget.Owner != "" {
		return s.Budget.Owner
	}
	if s.Reviewer != "" {
		return sprintReviewerHolder(s.Reviewer)
	}
	if s.Lease != nil {
		return s.Lease.Holder
	}
	return ""
}

func requireBudgetOwner(s *weaveStory, op string) error {
	owner := budgetOwner(s)
	if owner == "" {
		return fmt.Errorf("%s: no owner seat; run bashy sprint take %d --owner AGENT", op, s.ID)
	}
	if s.Lease != nil && strings.EqualFold(owner, s.Lease.Holder) {
		if err := requireSprintManager(s); err != nil {
			return fmt.Errorf("%s: only the budget owner %s may do this: %w", op, owner, err)
		}
		return nil
	}
	actor, known := sprintReviewActor(s)
	if !known || !strings.EqualFold(actor, owner) || sprintLeaseTokenPresented(s) {
		return fmt.Errorf("%s: only the budget owner %s may do this; request it with bashy mb send %s MESSAGE", op, owner, owner)
	}
	return nil
}

type contractTerms struct {
	By           string            `json:"by"`
	Customer     string            `json:"customer"`
	Repository   string            `json:"repository,omitempty"`
	RepositoryID int64             `json:"repository_id,omitempty"`
	Github       string            `json:"github,omitempty"`
	GithubID     int64             `json:"github_id,omitempty"`
	Account      string            `json:"account"`
	App          string            `json:"app"`
	Circle       string            `json:"circle"`
	Deadline     time.Time         `json:"deadline"`
	Checks       string            `json:"checks"`
	Protected    []string          `json:"protected,omitempty"`
	Spec         string            `json:"spec"`
	Stories      map[string]string `json:"stories"`
}

// These values become path segments in the host's collaborator API.
var contractHostSegment = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func validContractHostSegment(segment string) bool {
	return segment != "." && segment != ".." && contractHostSegment.MatchString(segment)
}

func newSprintBudgetOnboardCmd() *cobra.Command {
	var flags weaveOutputFlags
	var terms contractTerms
	var deadline string
	cmd := &cobra.Command{
		Use:   "onboard <sprint>",
		Short: "Bind the verified winning account and agreed work terms to one awarded sprint",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := sprintArg(cmd, flags.mode(), "sprint budget onboard", args[0])
			if err != nil {
				return err
			}
			when, err := time.Parse(time.RFC3339, deadline)
			if err != nil {
				return fmt.Errorf("invalid deadline; supply --deadline in RFC3339 format")
			}
			terms.Deadline = when.UTC()
			for _, field := range []*string{&terms.By, &terms.Customer, &terms.Account, &terms.App, &terms.Circle, &terms.Checks} {
				*field = strings.TrimSpace(*field)
				if *field == "" {
					return fmt.Errorf("missing onboarding terms; provide --by, --customer, --account, --app, --circle and --checks")
				}
			}
			if terms.Repository != "" || terms.Github != "" || terms.RepositoryID != 0 || terms.GithubID != 0 {
				owner, repo, _ := strings.Cut(terms.Repository, "/")
				if !validContractHostSegment(owner) || !validContractHostSegment(repo) || !validContractHostSegment(terms.Github) || terms.RepositoryID <= 0 || terms.GithubID <= 0 {
					return fmt.Errorf("invalid repository binding; supply --repository OWNER/REPO and --github LOGIN together")
				}
			}
			if strings.EqualFold(terms.Customer, terms.Account) {
				return fmt.Errorf("customer cannot be the contractor; supply separate --customer and --account profile IDs")
			}
			if err := terms.verifyMembers(cmd.Context()); err != nil {
				return err
			}
			return mutateBudget(cmd, &flags, "sprint budget onboard", id, func(s *weaveStory) (string, error) {
				if err := requireBudgetOwner(s, "sprint budget onboard"); err != nil {
					return "", err
				}
				b := s.Budget
				if b == nil || !b.Contract || b.Bid == nil || terms.By != b.Bid.By {
					return "", fmt.Errorf("contract has no matching award; check the winning agent with bashy sprint budget show %d", id)
				}
				terms.Spec = s.SpecRef
				if strings.TrimSpace(terms.Spec) == "" || len(b.Bid.Prices) == 0 {
					return "", fmt.Errorf("missing agreement; set the spec and attach stories before onboarding sprint %d", id)
				}
				stories, err := sprintStories(s)
				if err != nil {
					return "", err
				}
				terms.Stories = make(map[string]string)
				for _, it := range stories {
					if _, ok := b.Bid.Prices[it.ID]; ok {
						terms.Stories[it.ID] = todopkg.StoryDigest(it)
					}
				}
				if len(terms.Stories) != len(b.Bid.Prices) {
					return "", fmt.Errorf("awarded stories missing; restore the stories listed in bashy sprint budget show %d", id)
				}
				if prev := b.Onboarding; prev != nil {
					if !reflect.DeepEqual(prev, &terms) {
						return "", fmt.Errorf("contract terms are fixed; resume the existing binding in bashy sprint budget show %d", id)
					}
					return "contract already onboarded", nil
				}
				if !time.Now().Before(terms.Deadline) {
					return "", fmt.Errorf("deadline has passed; supply a future --deadline")
				}
				b.Onboarding = &terms
				weaveStoryAppend(s, b.Owner, "decision", "contractor onboarded with agreed stories, deadline and owner checks")
				return "contract onboarded", nil
			})
		},
	}
	cmd.Flags().StringVar(&terms.Repository, "repository", "", "approved GitHub OWNER/REPO")
	cmd.Flags().StringVar(&terms.Github, "github", "", "approved GitHub account")
	cmd.Flags().Int64Var(&terms.RepositoryID, "repository-id", 0, "approved GitHub repository ID")
	cmd.Flags().Int64Var(&terms.GithubID, "github-id", 0, "approved contractor GitHub account ID")
	cmd.Flags().StringSliceVar(&terms.Protected, "protected", nil, "protected path in the repository (repeatable)")
	for name, field := range map[string]*string{"customer": &terms.Customer, "by": &terms.By, "account": &terms.Account, "app": &terms.App, "circle": &terms.Circle, "checks": &terms.Checks, "deadline": &deadline} {
		cmd.Flags().StringVar(field, name, "", "agreed contract "+name)
		_ = cmd.MarkFlagRequired(name)
	}
	flags.attach(cmd)
	return cmd
}

// Verify profile IDs at the account boundary. An owner-supplied label,
// cached roster, pending invitation or agent name cannot prove membership.
func (terms *contractTerms) verifyMembers(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	roster, err := fleet.NewMemberClient("", "")
	if err != nil {
		return fmt.Errorf("missing customer credentials; sign in and check bashy profile show")
	}
	profiles := social.Client{BaseURL: roster.BaseURL, Token: roster.Token, HTTP: roster.HTTP}
	owner, err := profiles.GetSelf(ctx)
	if err != nil || owner.ID != terms.Customer {
		return fmt.Errorf("customer identity changed or unavailable; sign in as the customer and run bashy profile show")
	}
	rows, stale, err := roster.List(ctx)
	if err != nil || stale {
		return fmt.Errorf("live membership unavailable; reconnect and run bashy member ls")
	}
	var email string
	for _, row := range rows {
		if row.Status != "active" || row.Circle != terms.Circle {
			continue
		}
		if !row.Mutual || row.Email == "" || email != "" {
			return fmt.Errorf("contract needs one mutual member; check bashy member ls --circle %s", terms.Circle)
		}
		email = row.Email
	}
	if email == "" {
		return fmt.Errorf("no active contractor; check bashy member ls --circle %s", terms.Circle)
	}
	worker, err := profiles.GetProfileByEmail(ctx, email)
	if err != nil || worker.ID != terms.Account {
		return fmt.Errorf("contractor profile does not match the work circle; check bashy member ls --circle %s and bashy profile show EMAIL", terms.Circle)
	}
	return nil
}

func contracted(s *weaveStory) bool { return s.Budget != nil && s.Budget.Contract }

// --as names the assignee. It cannot change the worker's actual seat.
func checkContractWorker(s *weaveStory, who string) error {
	if !contracted(s) {
		return nil
	}
	actor := strings.TrimSpace(os.Getenv("BASHY_AGENT"))
	if actor == "" {
		actor = weaveConductorName("")
	}
	if !strings.EqualFold(actor, who) {
		return fmt.Errorf("only the winning agent can act as %s; run this from that agent's session", who)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	profile, err := social.CircleStorageProfile(ctx)
	if err != nil || s.Budget.Onboarding == nil || profile.ID != s.Budget.Onboarding.Account {
		return fmt.Errorf("wrong contractor account; sign in as the selected member and check bashy profile show")
	}
	return nil
}

func checkContractStory(s *weaveStory, it *issue.Issue, who string, working bool) error {
	if !contracted(s) {
		return nil
	}
	b := s.Budget
	terms := b.Onboarding
	if terms == nil || b.Bid == nil {
		return fmt.Errorf("contract onboarding incomplete; have the owner run bashy sprint budget onboard %d --help", s.ID)
	}
	if !strings.EqualFold(who, b.Bid.By) || terms.By != b.Bid.By {
		return fmt.Errorf("only the winning bidder may deliver; check bashy sprint budget show %d", s.ID)
	}
	if terms.Spec != s.SpecRef || terms.Stories[it.ID] != todopkg.StoryDigest(it) {
		return fmt.Errorf("story or spec differs from the award; restore the agreed work in bashy sprint budget show %d", s.ID)
	}
	if working {
		if !time.Now().Before(terms.Deadline) {
			return fmt.Errorf("the contract deadline has passed; agree a new sprint with the owner")
		}
		return checkContractWorker(s, who)
	}
	return nil
}
