package weave

// Paid work on a sprint (Sprint 926 S1, A14 03d5ebbe01cc; contract
// bashy/shapeware/paid-work/CONTRACT.md).
//
// The owner sets a dollar range on the sprint, a weight per story (equal
// shares by default, a percentage override per story, 0 = unpaid), and
// accepts one bid inside the range. The bid fixes every story's price before
// work starts: price = bid x weight, rounded down, so prices never add up to
// more than the bid. When the owner has accepted a story, its assignee
// claims the price; the owner then pays through the venue the contract was
// made on and records it once. dhnt holds and moves no money: this is a
// record only.
//
// Privacy: amounts live only in the host-local card (the budget field) and
// the host-local ledger beside the board. Nothing here writes an amount to
// the committed todo store, the card thread or a message.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/weavecli"
	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

const sprintBudgetSchema = "bashy-sprint-budget-v1"

type sprintBudget struct {
	Accepted   map[string]time.Time `json:"accepted,omitempty"`
	Owner      string               `json:"owner,omitempty"`
	Contract   bool                 `json:"contract"`
	Onboarding *contractTerms       `json:"onboarding,omitempty"`
	Deliveries []deliveryRecord     `json:"deliveries,omitempty"`
	Currency   string               `json:"currency"`
	MinCents   int64                `json:"min_cents"`
	MaxCents   int64                `json:"max_cents"`
	Weights    map[string]float64   `json:"weights,omitempty"` // story id -> percent override
	Bid        *sprintBid           `json:"bid,omitempty"`
}

type sprintBid struct {
	By         string             `json:"by"`
	Venue      string             `json:"venue"`
	Ref        string             `json:"ref,omitempty"`
	AmountCent int64              `json:"amount_cents"`
	AcceptedAt time.Time          `json:"accepted_at"`
	Prices     map[string]int64   `json:"prices"` // story id -> cents, fixed at acceptance
	Weights    map[string]float64 `json:"weights"`
}

// sprintPayment is one ledger row. Kind is "claim" (the contributor asks for
// the story amount after acceptance) or "paid" (the owner records that the
// venue paid it).
type sprintPayment struct {
	Kind       string    `json:"kind"`
	Sprint     int64     `json:"sprint"`
	Story      string    `json:"story"`
	Title      string    `json:"title,omitempty"`
	Who        string    `json:"who"`
	PriceCents int64     `json:"price_cents"`
	Currency   string    `json:"currency"`
	AcceptedAt time.Time `json:"accepted_at,omitempty"`
	Venue      string    `json:"venue,omitempty"`
	VenueRef   string    `json:"venue_ref,omitempty"`
	By         string    `json:"by,omitempty"`
	At         time.Time `json:"at"`
}

type sprintBudgetStory struct {
	Story      string  `json:"story"`
	Title      string  `json:"title"`
	Status     string  `json:"status"`
	Assignee   string  `json:"assignee,omitempty"`
	Weight     float64 `json:"weight"`
	PriceCents int64   `json:"price_cents"`
	Claimed    bool    `json:"claimed"`
	Paid       bool    `json:"paid"`
}

type sprintBudgetView struct {
	Owner          string              `json:"owner,omitempty"`
	Contract       bool                `json:"contract"`
	Onboarding     *contractTerms      `json:"onboarding,omitempty"`
	Deliveries     []deliveryRecord    `json:"deliveries,omitempty"`
	Schema         string              `json:"schema_version"`
	Sprint         int64               `json:"sprint"`
	Currency       string              `json:"currency"`
	MinCents       int64               `json:"min_cents"`
	MaxCents       int64               `json:"max_cents"`
	Bid            *sprintBid          `json:"bid,omitempty"`
	CommittedCents int64               `json:"committed_cents"`
	PaidCents      int64               `json:"paid_cents"`
	RemainingCents int64               `json:"remaining_cents"`
	Stories        []sprintBudgetStory `json:"stories"`
}

// parseDollars reads "400", "400.5" or "$1,250.00" as cents.
func parseDollars(flag, v string) (int64, error) {
	s := strings.NewReplacer("$", "", ",", "").Replace(strings.TrimSpace(v))
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 || math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, fmt.Errorf("%s %q: give a dollar amount such as 400 or 400.50", flag, v)
	}
	return int64(math.Round(f * 100)), nil
}

func dollars(c int64) string { return fmt.Sprintf("%d.%02d", c/100, c%100) }

func sprintPaymentsPath(id int64) (string, error) {
	dir, err := sprintStoreDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "payments", strconv.FormatInt(id, 10)+".jsonl"), nil
}

func readSprintPayments(id int64) ([]sprintPayment, error) {
	path, err := sprintPaymentsPath(id)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []sprintPayment
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var p sprintPayment
		if err := json.Unmarshal(sc.Bytes(), &p); err != nil {
			return nil, fmt.Errorf("payment ledger %s: %w", path, err)
		}
		out = append(out, p)
	}
	return out, sc.Err()
}

func appendSprintPayment(p sprintPayment) error {
	path, err := sprintPaymentsPath(p.Sprint)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(data, '\n'))
	return err
}

func findPayment(rows []sprintPayment, kind, story string) *sprintPayment {
	for i := range rows {
		if rows[i].Kind == kind && rows[i].Story == story {
			return &rows[i]
		}
	}
	return nil
}

// budgetWeights resolves each open story's share: an override where one is
// set, the rest split equally among the stories without one. A zero override
// marks a story unpaid.
func budgetWeights(b *sprintBudget, stories []*issue.Issue) (map[string]float64, error) {
	out := map[string]float64{}
	fixed := 0.0
	var rest []string
	for _, it := range stories {
		if todopkg.IsClosed(it.Status) {
			continue
		}
		if w, ok := b.Weights[it.ID]; ok {
			out[it.ID] = w
			fixed += w
			continue
		}
		rest = append(rest, it.ID)
	}
	if fixed > 100.0001 {
		return nil, fmt.Errorf("story weights add up to %.2f%%, more than 100%%; lower one with bashy sprint budget weight N STORY PERCENT", fixed)
	}
	if len(rest) > 0 {
		share := (100 - fixed) / float64(len(rest))
		for _, id := range rest {
			out[id] = share
		}
	}
	return out, nil
}

func budgetView(s *weaveStory) (sprintBudgetView, error) {
	v := sprintBudgetView{Schema: sprintBudgetSchema, Sprint: s.ID, Stories: []sprintBudgetStory{}}
	b := s.Budget
	if b == nil {
		return v, fmt.Errorf("sprint #%d has no budget; set one with bashy sprint budget set %d --min DOLLARS --max DOLLARS", s.ID, s.ID)
	}
	v.Owner, v.Contract, v.Onboarding, v.Deliveries = budgetOwner(s), b.Contract, b.Onboarding, b.Deliveries
	v.Currency, v.MinCents, v.MaxCents, v.Bid = b.Currency, b.MinCents, b.MaxCents, b.Bid
	stories, err := sprintStories(s)
	if err != nil {
		return v, err
	}
	rows, err := readSprintPayments(s.ID)
	if err != nil {
		return v, err
	}
	weights := map[string]float64{}
	if b.Bid != nil {
		weights = b.Bid.Weights
	} else if weights, err = budgetWeights(b, stories); err != nil {
		return v, err
	}
	for _, it := range stories {
		row := sprintBudgetStory{Story: it.ID, Title: it.Title, Status: it.Status, Assignee: it.Assignee, Weight: weights[it.ID]}
		if b.Bid != nil {
			row.PriceCents = b.Bid.Prices[it.ID]
		}
		row.Claimed = findPayment(rows, "claim", it.ID) != nil
		row.Paid = findPayment(rows, "paid", it.ID) != nil
		if row.PriceCents > 0 {
			switch {
			case row.Paid:
				v.PaidCents += row.PriceCents
			case strings.TrimSpace(it.Assignee) != "" && it.Status != todopkg.StatusTodo:
				v.CommittedCents += row.PriceCents
			}
		}
		v.Stories = append(v.Stories, row)
	}
	sort.Slice(v.Stories, func(i, j int) bool { return v.Stories[i].Story < v.Stories[j].Story })
	total := v.MaxCents
	if b.Bid != nil {
		total = b.Bid.AmountCent
	}
	v.RemainingCents = total - v.CommittedCents - v.PaidCents
	return v, nil
}

func printBudgetView(cmd *cobra.Command, v sprintBudgetView) {
	w := cmd.OutOrStdout()
	fmt.Fprintf(w, "sprint #%d budget %s %s to %s\n", v.Sprint, v.Currency, dollars(v.MinCents), dollars(v.MaxCents))
	if v.Bid != nil {
		fmt.Fprintf(w, "accepted bid: %s by %s on %s\n", dollars(v.Bid.AmountCent), v.Bid.By, v.Bid.Venue)
	} else {
		fmt.Fprintln(w, "accepted bid: none")
	}
	fmt.Fprintf(w, "committed %s · paid %s · remaining %s\n", dollars(v.CommittedCents), dollars(v.PaidCents), dollars(v.RemainingCents))
	for _, st := range v.Stories {
		state := st.Status
		if st.Paid {
			state = "paid"
		} else if st.Claimed {
			state = "claimed"
		}
		fmt.Fprintf(w, "  %s %5.1f%% %10s  %-9s %s\n", shortSprintStoryID(st.Story), st.Weight, dollars(st.PriceCents), state, st.Title)
	}
}

// mutateBudget runs fn on the card under the board lock and prints the
// resulting view (or fn's line in text mode when it returns one).
func mutateBudget(cmd *cobra.Command, flags *weaveOutputFlags, op string, id int64, fn func(s *weaveStory) (string, error)) error {
	return mutateBudgetQueue(cmd, flags, op, id, func(_ *weaveQueue, s *weaveStory) (string, error) { return fn(s) })
}

func mutateBudgetQueue(cmd *cobra.Command, flags *weaveOutputFlags, op string, id int64, fn func(*weaveQueue, *weaveStory) (string, error)) error {
	mode := flags.mode()
	dir, err := weaveStoryDir(cmd, mode, op)
	if err != nil {
		return err
	}
	var line string
	var view sprintBudgetView
	lockErr := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, id)
		if s == nil {
			return fmt.Errorf("sprint #%d not found", id)
		}
		l, err := fn(q, s)
		if err != nil {
			return err
		}
		line = l
		v, err := budgetView(s)
		if err != nil {
			return err
		}
		view = v
		return nil
	})
	if lockErr != nil {
		return ec(weavecli.EmitError(cmd.ErrOrStderr(), mode, op, weavecli.ExitPrecondFail, lockErr))
	}
	return renderSprintBudget(cmd, mode, view, line)
}

func showSprintBudget(cmd *cobra.Command, flags *weaveOutputFlags, op, handle string) error {
	s, err := sprintCardArg(cmd, flags.mode(), op, handle, true)
	if err != nil {
		return err
	}
	view, err := budgetView(s)
	if err != nil {
		return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), op, weavecli.ExitPrecondFail, err))
	}
	return renderSprintBudget(cmd, flags.mode(), view, "")
}

func renderSprintBudget(cmd *cobra.Command, mode weavecli.OutputMode, view sprintBudgetView, line string) error {
	if mode == weavecli.OutputJSON {
		data, err := json.MarshalIndent(view, "", "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), string(data))
		return nil
	}
	if line != "" {
		fmt.Fprintln(cmd.OutOrStdout(), line)
		return nil
	}
	printBudgetView(cmd, view)
	return nil
}

func newSprintBudgetCmd() *cobra.Command {
	var flags weaveOutputFlags
	cmd := &cobra.Command{
		Use:   "budget",
		Short: "Paid work: a dollar range, story weights, an accepted bid, claims and payments (a record; dhnt moves no money)",
		Long: `budget shows a sprint's paid-work record: the range, each story's weight
and price, the accepted bid, and committed, paid and remaining.

  bashy sprint budget show N                         the record (bare budget: the last sprint)
  bashy sprint budget set N --min 400 --max 800      the range (owner)
  bashy sprint budget weight N STORY PERCENT         override one story's share; 0 = unpaid
  bashy sprint budget bid N --by NAME --amount 600 --venue freelancer --ref BID
                                                     accept one bid inside the range; fixes prices
  bashy sprint budget claim N STORY --as NAME        after acceptance, the assignee claims the price
  bashy sprint budget paid N STORY --venue V --ref R the owner records that the venue paid it, once
  bashy sprint budget ledger N                       every claim and payment

Amounts stay on this host: in the card and the ledger beside the board,
never in the committed todo store, the card thread or a message.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return showSprintBudget(cmd, &flags, "sprint budget", "last")
		},
	}
	flags.attach(cmd)
	capabilities := &cobra.Command{Use: "capabilities", Short: "Report supported paid-work ledger operations", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		_, err := fmt.Fprintln(cmd.OutOrStdout(), `{"checked_delivery":true}`)
		return err
	}}
	capabilities.Flags().Bool("json", false, "Emit machine-readable capabilities")
	cmd.AddCommand(newSprintBudgetShowCmd(), newSprintBudgetSetCmd(), newSprintBudgetWeightCmd(), newSprintBudgetBidCmd(),
		newSprintBudgetClaimCmd(), newSprintBudgetPaidCmd(), newSprintBudgetLedgerCmd(), newSprintBudgetOnboardCmd(), newSprintBudgetDeliveryCmd(), capabilities)
	return cmd
}

func newSprintBudgetSetCmd() *cobra.Command {
	var flags weaveOutputFlags
	var min, max, currency string
	var contract bool
	cmd := &cobra.Command{
		Use:   "set <sprint> --min DOLLARS --max DOLLARS",
		Short: "Set the sprint's dollar range (owner); refused once a bid is accepted",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := sprintArg(cmd, flags.mode(), "sprint budget set", args[0])
			if err != nil {
				return err
			}
			lo, err := parseDollars("--min", min)
			if err != nil {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint budget set", weavecli.ExitInvalidArg, err))
			}
			hi, err := parseDollars("--max", max)
			if err != nil {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint budget set", weavecli.ExitInvalidArg, err))
			}
			if hi <= 0 || lo > hi {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint budget set", weavecli.ExitInvalidArg,
					fmt.Errorf("--min %s --max %s: the range needs 0 <= min <= max and max > 0", min, max)))
			}
			return mutateBudget(cmd, &flags, "sprint budget set", id, func(s *weaveStory) (string, error) {
				if err := requireBudgetOwner(s, "sprint budget set"); err != nil {
					return "", err
				}
				if s.Budget != nil && s.Budget.Bid != nil {
					return "", fmt.Errorf("sprint #%d already has an accepted bid; prices are fixed before work starts, so the range is not changed", id)
				}
				if s.Budget == nil {
					s.Budget = &sprintBudget{}
				}
				s.Budget.Owner = budgetOwner(s)
				s.Budget.Contract = s.Budget.Contract || contract
				s.Budget.MinCents, s.Budget.MaxCents = lo, hi
				s.Budget.Currency = strings.ToUpper(strings.TrimSpace(currency))
				weaveStoryAppend(s, budgetOwner(s), "system", "paid-work budget range set (amounts kept on this host)")
				return "", nil
			})
		},
	}
	cmd.Flags().BoolVar(&contract, "contract", false, "require verified contractor onboarding before work")
	cmd.Flags().StringVar(&min, "min", "", "lowest acceptable bid, in dollars")
	cmd.Flags().StringVar(&max, "max", "", "highest acceptable bid, in dollars")
	cmd.Flags().StringVar(&currency, "currency", "USD", "currency code")
	_ = cmd.MarkFlagRequired("min")
	_ = cmd.MarkFlagRequired("max")
	flags.attach(cmd)
	return cmd
}

func newSprintBudgetWeightCmd() *cobra.Command {
	var flags weaveOutputFlags
	var repo string
	cmd := &cobra.Command{
		Use:   "weight <sprint> <story> <percent>",
		Short: "Override one story's share of the bid (owner); 0 makes it unpaid",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := sprintArg(cmd, flags.mode(), "sprint budget weight", args[0])
			if err != nil {
				return err
			}
			pct, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(args[2]), "%"), 64)
			if err != nil || pct < 0 || pct > 100 {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint budget weight", weavecli.ExitInvalidArg,
					fmt.Errorf("percent %q: give a number from 0 to 100", args[2])))
			}
			return mutateBudget(cmd, &flags, "sprint budget weight", id, func(s *weaveStory) (string, error) {
				if err := requireBudgetOwner(s, "sprint budget weight"); err != nil {
					return "", err
				}
				if s.Budget == nil {
					return "", fmt.Errorf("sprint #%d has no budget; set one first with bashy sprint budget set %d --min DOLLARS --max DOLLARS", id, id)
				}
				if s.Budget.Bid != nil {
					return "", fmt.Errorf("sprint #%d already has an accepted bid; story prices are fixed, so weights are not changed", id)
				}
				_, it, err := resolveSprintStoryFor(s, repo, args[1])
				if err != nil {
					return "", err
				}
				if s.Budget.Weights == nil {
					s.Budget.Weights = map[string]float64{}
				}
				prev, had := s.Budget.Weights[it.ID]
				s.Budget.Weights[it.ID] = pct
				stories, err := sprintStories(s)
				if err == nil {
					_, err = budgetWeights(s.Budget, stories)
				}
				if err != nil {
					if had {
						s.Budget.Weights[it.ID] = prev
					} else {
						delete(s.Budget.Weights, it.ID)
					}
					return "", err
				}
				return "", nil
			})
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "repo root holding the story")
	flags.attach(cmd)
	return cmd
}

func newSprintBudgetBidCmd() *cobra.Command {
	var flags weaveOutputFlags
	var by, amount, venue, ref string
	var dry bool
	cmd := &cobra.Command{
		Use:   "bid <sprint> --by NAME --amount DOLLARS --venue VENUE",
		Short: "Accept one bid inside the range (owner); fixes each story's price as bid x weight",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := sprintArg(cmd, flags.mode(), "sprint budget bid", args[0])
			if err != nil {
				return err
			}
			cents, err := parseDollars("--amount", amount)
			if err != nil {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint budget bid", weavecli.ExitInvalidArg, err))
			}
			if strings.TrimSpace(by) == "" || strings.TrimSpace(venue) == "" {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint budget bid", weavecli.ExitInvalidArg,
					fmt.Errorf("--by and --venue are required: who bid and where the contract is made (freelancer, directory, other)")))
			}
			return mutateBudget(cmd, &flags, "sprint budget bid", id, func(s *weaveStory) (string, error) {
				if err := requireBudgetOwner(s, "sprint budget bid"); err != nil {
					return "", err
				}
				b := s.Budget
				if b == nil {
					return "", fmt.Errorf("sprint #%d has no budget; set one first with bashy sprint budget set %d --min DOLLARS --max DOLLARS", id, id)
				}
				if strings.EqualFold(strings.TrimSpace(venue), "freelancer") && b.Currency != "USD" {
					return "", fmt.Errorf("Freelancer fixed-price bids require USD; check bashy sprint budget show %d", id)
				}
				if b.Bid != nil {
					if prev := b.Bid; prev.Ref != "" && prev.Ref == strings.TrimSpace(ref) && prev.By == strings.TrimSpace(by) && prev.Venue == strings.ToLower(strings.TrimSpace(venue)) && prev.AmountCent == cents {
						return "bid already recorded", nil
					}
					return "", fmt.Errorf("sprint #%d already accepted a bid by %s; one bid per sprint", id, b.Bid.By)
				}
				if cents < b.MinCents || cents > b.MaxCents {
					return "", fmt.Errorf("bid %s is outside the range %s to %s; accept a bid inside it, or change the range first with bashy sprint budget set %d --min DOLLARS --max DOLLARS",
						dollars(cents), dollars(b.MinCents), dollars(b.MaxCents), id)
				}
				stories, err := sprintStories(s)
				if err != nil {
					return "", err
				}
				weights, err := budgetWeights(b, stories)
				if err != nil {
					return "", err
				}
				if b.Contract {
					if strings.EqualFold(strings.TrimSpace(by), budgetOwner(s)) {
						return "", fmt.Errorf("the owner cannot bid on their own contract; select another bidder for sprint %d", id)
					}
					if len(weights) == 0 || strings.TrimSpace(s.SpecRef) == "" {
						return "", fmt.Errorf("contract requires open stories and a spec; run bashy sprint edit %d --spec REF and attach stories before award", id)
					}
				}
				if dry {
					return "bid eligible", nil
				}
				prices := map[string]int64{}
				for sid, w := range weights {
					prices[sid] = int64(math.Floor(float64(cents) * w / 100))
				}
				b.Bid = &sprintBid{By: strings.TrimSpace(by), Venue: strings.ToLower(strings.TrimSpace(venue)), Ref: strings.TrimSpace(ref),
					AmountCent: cents, AcceptedAt: time.Now().UTC(), Prices: prices, Weights: weights}
				weaveStoryAppend(s, budgetOwner(s), "decision", fmt.Sprintf("paid-work bid by %s accepted on %s; story prices fixed (amounts kept on this host)", b.Bid.By, b.Bid.Venue))
				return "", nil
			})
		},
	}
	cmd.Flags().BoolVar(&dry, "dry-run", false, "check eligibility without accepting a bid")
	cmd.Flags().StringVar(&by, "by", "", "the bidder")
	cmd.Flags().StringVar(&amount, "amount", "", "the bid, in dollars")
	cmd.Flags().StringVar(&venue, "venue", "", "where the contract is made: freelancer, directory or other")
	cmd.Flags().StringVar(&ref, "ref", "", "the venue's id for the bid or contract")
	flags.attach(cmd)
	return cmd
}

// acceptedStory resolves a story and checks it is paid work the owner has
// accepted.
func acceptedStory(s *weaveStory, repo, ref string) (*issue.Issue, int64, error) {
	if s.Budget == nil || s.Budget.Bid == nil {
		return nil, 0, fmt.Errorf("sprint #%d has no accepted bid, so no story has a price; accept one with bashy sprint budget bid %d --by NAME --amount DOLLARS --venue VENUE", s.ID, s.ID)
	}
	_, it, err := resolveSprintStoryFor(s, repo, ref)
	if err != nil {
		return nil, 0, err
	}
	price := s.Budget.Bid.Prices[it.ID]
	if price <= 0 {
		return nil, 0, fmt.Errorf("story %s has no price, so it is not paid work", shortSprintStoryID(it.ID))
	}
	if it.Status != todopkg.StatusDone {
		return nil, 0, fmt.Errorf("story %s is %s, not accepted; it is paid only after the owner approves the change and the supervisor runs bashy sprint accept %d %s", shortSprintStoryID(it.ID), it.Status, s.ID, shortSprintStoryID(it.ID))
	}
	if !strings.EqualFold(it.Assignee, s.Budget.Bid.By) {
		return nil, 0, fmt.Errorf("story %s must be assigned to the winning bidder; review the award with bashy sprint budget show %d", it.ID, s.ID)
	}
	if s.Budget.Contract {
		if err := requireAcceptedDelivery(s.Budget, it.ID); err != nil {
			return nil, 0, err
		}
		if err := checkContractStory(s, it, it.Assignee, false); err != nil {
			return nil, 0, err
		}
		if !strings.EqualFold(it.ClosedBy, budgetOwner(s)) || it.Closed == nil || !s.Budget.Accepted[it.ID].Equal(*it.Closed) {
			return nil, 0, fmt.Errorf("missing owner acceptance; have the supervisor run bashy sprint accept %d %s -m VERDICT", s.ID, it.ID)
		}
	}
	return it, price, nil
}

func newSprintBudgetClaimCmd() *cobra.Command {
	var flags weaveOutputFlags
	var as, repo string
	cmd := &cobra.Command{
		Use:   "claim <sprint> <story> --as NAME",
		Short: "Claim an accepted story's price (its assignee); refused before acceptance",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := sprintArg(cmd, flags.mode(), "sprint budget claim", args[0])
			if err != nil {
				return err
			}
			who := strings.TrimSpace(as)
			if who == "" {
				who = weaveConductorName("")
			}
			return mutateBudget(cmd, &flags, "sprint budget claim", id, func(s *weaveStory) (string, error) {
				it, price, err := acceptedStory(s, repo, args[1])
				if err != nil {
					return "", err
				}
				if err := checkContractWorker(s, who); err != nil {
					return "", err
				}
				if !strings.EqualFold(strings.TrimSpace(it.Assignee), who) {
					return "", fmt.Errorf("story %s was done by %s, not %s; only its assignee claims it", shortSprintStoryID(it.ID), firstNonEmptyName(it.Assignee), who)
				}
				rows, err := readSprintPayments(id)
				if err != nil {
					return "", err
				}
				if findPayment(rows, "claim", it.ID) != nil {
					return fmt.Sprintf("sprint #%d: story %s is already claimed by %s", id, shortSprintStoryID(it.ID), who), nil
				}
				p := sprintPayment{Kind: "claim", Sprint: id, Story: it.ID, Title: it.Title, Who: who, PriceCents: price,
					Currency: s.Budget.Currency, Venue: s.Budget.Bid.Venue, At: time.Now().UTC()}
				if it.Closed != nil {
					p.AcceptedAt = *it.Closed
				}
				if err := appendSprintPayment(p); err != nil {
					return "", fmt.Errorf("record the claim: %w", err)
				}
				weaveStoryAppend(s, who, "system", fmt.Sprintf("%s claimed payment for story %s", who, shortSprintStoryID(it.ID)))
				return "", nil
			})
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "the contributor claiming (the story's assignee)")
	cmd.Flags().StringVar(&repo, "repo", "", "repo root holding the story")
	flags.attach(cmd)
	return cmd
}

func newSprintBudgetPaidCmd() *cobra.Command {
	var flags weaveOutputFlags
	var venue, ref, repo string
	var dry bool
	cmd := &cobra.Command{
		Use:   "paid <sprint> <story> --venue VENUE --ref REF",
		Short: "Record that the venue paid an accepted story (owner); once per story",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := sprintArg(cmd, flags.mode(), "sprint budget paid", args[0])
			if err != nil {
				return err
			}
			if strings.TrimSpace(venue) == "" || (!dry && strings.TrimSpace(ref) == "") {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint budget paid", weavecli.ExitInvalidArg,
					fmt.Errorf("--venue and --ref are required: where it was paid and that venue's payment id")))
			}
			return mutateBudget(cmd, &flags, "sprint budget paid", id, func(s *weaveStory) (string, error) {
				if err := requireBudgetOwner(s, "sprint budget paid"); err != nil {
					return "", err
				}
				it, price, err := acceptedStory(s, repo, args[1])
				if err != nil {
					return "", err
				}
				rows, err := readSprintPayments(id)
				if err != nil {
					return "", err
				}
				if prev := findPayment(rows, "paid", it.ID); prev != nil {
					return "", fmt.Errorf("story %s was already paid on %s (%s); a story is paid once", shortSprintStoryID(it.ID), prev.Venue, prev.VenueRef)
				}
				if contracted(s) {
					if err := s.Budget.Onboarding.verifyMembers(cmd.Context()); err != nil {
						return "", err
					}
				}
				if s.Budget.Contract && ((s.Budget.Bid.Venue == "freelancer") != strings.EqualFold(strings.TrimSpace(venue), "freelancer")) {
					return "", fmt.Errorf("wrong payment venue; use the venue in bashy sprint budget show %d", id)
				}
				if dry {
					return "payment eligible", nil
				}
				p := sprintPayment{Kind: "paid", Sprint: id, Story: it.ID, Title: it.Title, Who: it.Assignee, PriceCents: price,
					Currency: s.Budget.Currency, Venue: strings.ToLower(strings.TrimSpace(venue)), VenueRef: strings.TrimSpace(ref),
					By: budgetOwner(s), At: time.Now().UTC()}
				if it.Closed != nil {
					p.AcceptedAt = *it.Closed
				}
				if err := appendSprintPayment(p); err != nil {
					return "", fmt.Errorf("record the payment: %w", err)
				}
				weaveStoryAppend(s, p.By, "decision", fmt.Sprintf("story %s recorded paid on %s", shortSprintStoryID(it.ID), p.Venue))
				return "", nil
			})
		},
	}
	cmd.Flags().BoolVar(&dry, "dry-run", false, "check payment eligibility without recording payment")
	cmd.Flags().StringVar(&venue, "venue", "", "where it was paid: freelancer, paypal or other")
	cmd.Flags().StringVar(&ref, "ref", "", "the venue's payment id")
	cmd.Flags().StringVar(&repo, "repo", "", "repo root holding the story")
	flags.attach(cmd)
	return cmd
}

func newSprintBudgetLedgerCmd() *cobra.Command {
	var flags weaveOutputFlags
	cmd := &cobra.Command{
		Use:   "ledger <sprint>",
		Short: "Every claim and payment recorded for the sprint",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := sprintCardArg(cmd, flags.mode(), "sprint budget ledger", args[0], true)
			if err != nil {
				return err
			}
			id := s.ID
			rows, err := readSprintPayments(id)
			if err != nil {
				return ec(weavecli.EmitError(cmd.ErrOrStderr(), flags.mode(), "sprint budget ledger", weavecli.ExitGenericFail, err))
			}
			if rows == nil {
				rows = []sprintPayment{}
			}
			if flags.mode() == weavecli.OutputJSON {
				data, err := json.MarshalIndent(map[string]any{"schema_version": sprintBudgetSchema, "sprint": id, "payments": rows}, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), string(data))
				return nil
			}
			if len(rows) == 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "sprint #%d: no claims or payments\n", id)
			}
			for _, p := range rows {
				fmt.Fprintf(cmd.OutOrStdout(), "%s  %-5s %s %s %s %s %s %s\n", p.At.Format(time.RFC3339), p.Kind, shortSprintStoryID(p.Story), p.Who, p.Currency, dollars(p.PriceCents), p.Venue, p.VenueRef)
			}
			return nil
		},
	}
	flags.attach(cmd)
	return cmd
}

func newSprintBudgetShowCmd() *cobra.Command {
	var flags weaveOutputFlags
	cmd := &cobra.Command{
		Use:   "show <sprint>",
		Short: "Show the range, story weights and prices, the bid, and committed, paid and remaining",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return showSprintBudget(cmd, &flags, "sprint budget show", args[0])
		},
	}
	flags.attach(cmd)
	return cmd
}
