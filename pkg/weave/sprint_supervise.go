package weave

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/ask"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

// Use the card as the cursor. A retry after a timeout must join the same
// wait, even if the manager has already handed back and been recycled.
func supervisorDispatch(s *weaveStory, actor string) (string, time.Time) {
	for i := len(s.Thread) - 1; i >= 0; i-- {
		c := s.Thread[i]
		if c.Kind == kindStage && c.Author == actor && strings.HasPrefix(c.Body, "handoff to ") {
			to, _, ok := strings.Cut(strings.TrimPrefix(c.Body, "handoff to "), ": ")
			if ok {
				return to, c.At
			}
		}
	}
	return "", time.Time{}
}

type supervisionKey struct{}
type sprintPlan struct {
	Judge      string           `json:"judge"`
	Tests      string           `json:"tests"`
	Max        string           `json:"max"`
	Started    time.Time        `json:"started"`
	ReturnNote string           `json:"return_note,omitempty"`
	Returned   []sprintStoryRef `json:"returned,omitempty"`
	DeadlineMS int64            `json:"deadline_ms"`
}

func newSprintSuperviseCmd() *cobra.Command {
	var judge, tests string
	var maxTime time.Duration
	var trims, estimate, brief, band, cleanup, follow string
	var question, recommend string
	var resume, history bool
	var timeout time.Duration
	cmd := &cobra.Command{Use: "supervise N", Short: "Record the reviewed plan, lease a manager and wait for its return", Long: "Record the reviewed plan, lease a manager and wait for its return.\n\nReview the sprint first. The rule is one page: bashy supervisor. It covers what to inspect, how far to cut, and the terms this command records: an independent judge (--judge), the test level (--tests) and a hard stop (--max).", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		n := args[0]
		id, err := strconv.ParseInt(n, 10, 64)
		if err != nil || id <= 0 || timeout <= 0 {
			return fmt.Errorf("positive sprint number and timeout required")
		}
		dir, err := sprintStoreDir()
		if err != nil {
			return err
		}
		q, err := loadWeaveQueue(dir)
		if err != nil {
			return err
		}
		s := findWeaveStory(q, id)
		if s == nil || s.UUID == "" {
			return fmt.Errorf("no open sprint %d", id)
		}
		actor, ok := weaveConductorIdentity("")
		if !ok {
			return fmt.Errorf("supervisor seat identity required")
		}
		p, err := openSprintPool(cmd)
		if err != nil {
			return err
		}
		sessions, err := p.Sessions()
		if err != nil {
			return err
		}
		bound := false
		for _, x := range sessions {
			if x.ID == actor && x.Lease != "" && x.Request != nil && x.Request.Role == "supervisor" && (x.Request.Item == "sprint:"+s.UUID || strings.HasPrefix(x.Request.Item, "todo:") && s.SpecRef == x.Request.Item) {
				bound = true
				break
			}
		}
		if !bound {
			return fmt.Errorf("no supervisor lease for %s on sprint %d", actor, id)
		}
		if history {
			fmt.Fprintln(cmd.OutOrStdout(), supervisionHistory(q, s))
			return nil
		}
		run := func(argv ...string) error {
			sub := NewSprintCmd(WithSprintPool(func(context.Context) (*agentpool.Pool, error) { return p, nil }))
			sub.SetArgs(argv)
			sub.SetOut(cmd.OutOrStdout())
			sub.SetErr(cmd.ErrOrStderr())
			sub.SilenceUsage = true
			ctx := cmd.Context()
			if argv[0] == "handoff" {
				ctx = context.WithValue(ctx, supervisionKey{}, sprintPlan{Judge: judge, Tests: tests, Max: maxTime.String()})
			}
			return sub.ExecuteContext(ctx)
		}
		if question != "" {
			if s.Column == "done" || (recommend != "yes" && recommend != "no") {
				return fmt.Errorf("ask before closure and supply --recommend yes or no")
			}
			key := fmt.Sprintf("supervisor-question:%s:%x", s.UUID, sha256.Sum256([]byte(question)))
			r, err := ask.Find("key:" + key)
			if err != nil {
				r, err = ask.RaiseNeed(ask.NeedSpec{Kind: ask.NeedApproval, Title: question, At: "owner", Key: key, Sprint: n, Options: []ask.ApprovalOption{{ID: "yes"}, {ID: "no"}}, Recommend: recommend, Default: "no", CheckQuestion: true})
				if err != nil {
					return err
				}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Needs-you %s\n", r.ID)
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			d, err := ask.WaitDecision(ctx, r.ID)
			if err != nil {
				return err
			}
			if !r.IsNeed() || r.Approval.Need.Title != question || d.By != r.Approval.Need.Human || d.OnBehalfOf != "" {
				return fmt.Errorf("owner answer required")
			}
			fmt.Fprintln(cmd.OutOrStdout(), d.Verdict)
			if !d.Allowed() {
				return fmt.Errorf("owner declined; keep the affected work out of scope")
			}
			return nil
		}
		if cleanup != "" || follow != "" || s.Column == "done" {
			if s.Column != "done" || s.Reviewer != actor || strings.TrimSpace(cleanup) == "" || strings.TrimSpace(follow) == "" {
				return fmt.Errorf("after sprint end the reviewer must record --cleanup and --follow-up")
			}
			for _, c := range s.Thread {
				if c.Author == actor && strings.HasPrefix(c.Body, "Supervisor cleanup: ") {
					return nil
				}
			}
			store, err := todopkg.UserStore(todopkg.DefaultOwner)
			if err != nil {
				return err
			}
			title := "Supervisor follow-up for sprint " + n + " (" + s.UUID + ")"
			rows, err := store.List()
			if err != nil {
				return err
			}
			var ref string
			for _, it := range rows {
				if it.Title == title {
					ref = it.ID
					break
				}
			}
			if ref == "" {
				it, err := todopkg.Add(store, title, follow, "p2", nil, "", "")
				if err != nil {
					return err
				}
				ref = it.ID
			}
			return run("comment", n, "--kind", "review", "-m", "Supervisor cleanup: "+cleanup+"\nFollow-up: todo:"+ref)
		}
		if !resume {
			if strings.TrimSpace(trims) == "" || strings.TrimSpace(estimate) == "" || strings.TrimSpace(brief) == "" {
				return fmt.Errorf("record --trims, --estimate with measured basis and --brief before dispatch")
			}
			judge = strings.TrimSpace(judge)
			if judge == "" || strings.EqualFold(judge, "worker") || strings.EqualFold(judge, "manager") || strings.EqualFold(judge, "self") || strings.ContainsAny(judge, "\r\n") {
				return fmt.Errorf("independent judge required; rerun bashy sprint supervise %s with --judge REVIEWER", n)
			}
			if tests != "unit" && tests != "integration" && tests != "e2e" {
				return fmt.Errorf("missing or invalid test level; rerun bashy sprint supervise %s with --tests unit, integration or e2e", n)
			}
			if maxTime <= 0 {
				return fmt.Errorf("positive hard stop required; rerun bashy sprint supervise %s with --max DURATION (for example 6h)", n)
			}
			terms := fmt.Sprintf("Judge: %s. Tests: %s. Hard stop: %s.", judge, tests, maxTime)
			if _, err := sprintPoolBand("band:" + band); err != nil {
				return err
			}
			if s.PoolLease != "" || s.Reviewer != "" && (s.Reviewer != actor || s.Lease == nil || s.Lease.Holder != actor) {
				return fmt.Errorf("already dispatched; use --resume")
			}
			if err := run("take", n, "--owner", actor); err != nil {
				return err
			}
			if s.Column == "backlog" {
				if err := run("move", n, "doing"); err != nil {
					return err
				}
			}
			if err := run("comment", n, "--kind", "decision", "-m", "Plan trims: "+trims+"\n"+terms+"\nEstimate: "+estimate); err != nil {
				return err
			}
			message := fmt.Sprintf("Take sprint %s. %s Submit with evidence, confirm cleanup and hand back with bashy sprint handoff %s --to %s -m 'delivery and gaps'. Reviewer retains acceptance and end.", n, terms+" "+brief, n, actor)
			if err := run("handoff", n, "--to", "band:"+band, "--reviewer", actor, "-m", message); err != nil {
				return err
			}
			q, err = loadWeaveQueue(dir)
			if err != nil {
				return err
			}
			s = findWeaveStory(q, id)
		}
		if s == nil || s.Reviewer != actor {
			return fmt.Errorf("no matching reviewer")
		}
		manager, start := supervisorDispatch(s, actor)
		if manager == "" || start.IsZero() {
			return fmt.Errorf("no manager handoff found")
		}
		if err := run("wait", n, "--for", "handback", "--from", manager, "--to", actor, "--since", start.Format(time.RFC3339Nano), "--timeout", timeout.String()); err != nil {
			return err
		}
		if err := run("take", n, "--owner", actor); err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Handback verified. Follow the supervisor skill for independent review, acceptance, end and cleanup.")
		return nil
	}}
	f := cmd.Flags()
	f.StringVar(&question, "question", "", "ask an owner-only yes/no question through Needs-you")
	f.StringVar(&recommend, "recommend", "", "recommended owner answer (yes or no)")
	f.StringVar(&cleanup, "cleanup", "", "after end, record verified cleanup, delivery, gaps and pending decisions")
	f.StringVar(&follow, "follow-up", "", "grouped nonblocking findings for one follow-up todo")
	f.StringVar(&trims, "trims", "", "changes made at source")
	f.StringVar(&estimate, "estimate", "", "duration, measured basis and assumptions")
	f.StringVar(&brief, "brief", "", "reviewed manager brief")
	f.StringVar(&judge, "judge", "", "independent reviewer")
	f.StringVar(&tests, "tests", "", "unit, integration or e2e")
	f.DurationVar(&maxTime, "max", 0, "hard stop from manager handoff")
	f.StringVar(&band, "band", "L4", "manager band")
	f.BoolVar(&history, "history", false, "show measured delivery time for reviewed sprints sharing a repository")
	f.BoolVar(&resume, "resume", false, "resume waiting without dispatching again")
	f.DurationVar(&timeout, "timeout", 45*time.Minute, "maximum wait per invocation")
	return cmd
}

// SupervisorReport reads only closed cards and the leased reviewer's own
// completion note. Measure delivery at handback, excluding review time.
func SupervisorReport(item, actor string) (string, error) {
	dir, err := sprintStoreDir()
	if err != nil {
		return "", err
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		return "", err
	}
	for _, s := range q.Stories {
		if s.Column != "done" || s.Reviewer != actor || ("sprint:"+s.UUID != item && !(strings.HasPrefix(item, "todo:") && s.SpecRef == item)) {
			continue
		}
		elapsed := supervisorDelivery(s)
		var estimate, summary string
		for _, c := range s.Thread {
			if c.Author == actor {
				if _, basis, ok := strings.Cut(c.Body, "\nEstimate: "); ok && strings.HasPrefix(c.Body, "Plan trims: ") {
					estimate = basis
				}
				if text, ok := strings.CutPrefix(c.Body, "Supervisor cleanup: "); ok && c.Kind == "review" {
					summary = text
				}
			}
		}
		if summary != "" && estimate != "" && elapsed > 0 {
			return fmt.Sprintf("Sprint #%d · %s\nDelivery took %s. Estimate: %s\n%s", s.ID, s.Title, elapsed.Round(time.Second), estimate, summary), nil
		}
	}
	return "", nil
}

// Count every completed delivery round, excluding the review intervals.
func supervisorDelivery(s *weaveStory) time.Duration {
	var elapsed time.Duration
	var manager string
	var start time.Time
	for _, c := range s.Thread {
		if c.Kind != kindStage || c.At.IsZero() || !strings.HasPrefix(c.Body, "handoff to ") {
			continue
		}
		to, _, ok := strings.Cut(strings.TrimPrefix(c.Body, "handoff to "), ": ")
		if !ok {
			continue
		}
		if c.Author == s.Reviewer && s.Reviewer != "" {
			manager, start = to, c.At
		} else if manager != "" && c.Author == manager && to == s.Reviewer && c.At.After(start) {
			elapsed += c.At.Sub(start)
			manager = ""
		}
	}
	return elapsed
}

func supervisionHistory(q *weaveQueue, target *weaveStory) string {
	var samples []time.Duration
	for _, s := range q.Stories {
		if s == nil || s.ID == target.ID || s.Column != "done" || !slices.ContainsFunc(s.StoryRoots, func(root string) bool { return root != "" && slices.Contains(target.StoryRoots, root) }) {
			continue
		}
		if d := supervisorDelivery(s); d > 0 {
			samples = append(samples, d)
		}
	}
	n := len(samples)
	if n == 0 {
		return "no measured handbacks in these repositories"
	}
	slices.Sort(samples)
	median := samples[n/2]
	if n%2 == 0 {
		median = samples[n/2-1] + (median-samples[n/2-1])/2
	}
	return fmt.Sprintf("Median handoff to handback %s across %d completed sprints sharing a repository", median.Round(time.Second), n)
}
