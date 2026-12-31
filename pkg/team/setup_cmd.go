package team

import (
	"fmt"
	"io"
	"strconv"

	"github.com/spf13/cobra"
)

// newSetupCmd builds `bashy team setup`: a read-only preview by default,
// `--apply --plan-id ID` to apply it after approval, `--undo ID --apply` to
// reverse an apply, and the benchmark/leaderboard evidence previews.
func newSetupCmd(jsonOut *bool) *cobra.Command {
	var apply bool
	var planID, undoID, benchmarkAgent, leaderboardFile string
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Preview or apply a proposed chain of command for this computer",
		Args:  argsExactly(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			flags := cmd.Flags()
			undoSet, benchmarkSet, boardSet, planSet := flags.Changed("undo"), flags.Changed("benchmark"), flags.Changed("leaderboard"), flags.Changed("plan-id")
			modes := 0
			for _, set := range []bool{undoSet, benchmarkSet} {
				if set {
					modes++
				}
			}
			if modes > 1 || (boardSet && (undoSet || benchmarkSet)) || (undoSet && planSet) || (!apply && planSet) || (undoSet && undoID == "") || (benchmarkSet && benchmarkAgent == "") || (boardSet && leaderboardFile == "") {
				return refuse("bashy team setup", "incompatible or empty setup flags")
			}
			var rec SetupRecord
			var err error
			switch {
			case undoID != "":
				if !apply {
					return refuse("bashy team setup --undo ID --apply", "undo requires --apply to confirm")
				}
				var actor caller
				if actor, err = setupPersonWriter(); err != nil {
					return err
				}
				rec, err = UndoSetup(actor, undoID)
			case benchmarkAgent != "":
				if apply {
					if _, err = setupPersonWriter(); err != nil {
						return err
					}
					rec, err = ApplySetupBenchmark(benchmarkAgent, planID)
				} else {
					rec, err = PreviewSetupBenchmark(benchmarkAgent)
				}
			case apply:
				var actor caller
				if actor, err = setupPersonWriter(); err != nil {
					return err
				}
				rec, err = ApplySetup(actor, planID, leaderboardFile)
			default:
				rec, err = PreviewSetup(leaderboardFile)
			}
			if err != nil {
				return err
			}
			if *jsonOut {
				return writeJSON(cmd, rec)
			}
			renderSetup(cmd.OutOrStdout(), rec)
			return nil
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "verified person only: apply the previewed plan, or confirm --undo / --benchmark")
	cmd.Flags().StringVar(&planID, "plan-id", "", "the plan_id from a current preview; required with --apply")
	cmd.Flags().StringVar(&undoID, "undo", "", "undo_id from a previous apply; use with --apply to confirm")
	cmd.Flags().StringVar(&benchmarkAgent, "benchmark", "", "preview costs; with --apply run supported calibrated packs for an agent (person only)")
	cmd.Flags().StringVar(&leaderboardFile, "leaderboard", "", "offline attributed public leaderboard scores file for an estimate")
	return cmd
}

func renderSetup(w io.Writer, rec SetupRecord) {
	fmt.Fprintf(w, "team setup: %s (plan %s)\n", rec.Status, rec.PlanID)
	for _, s := range rec.Seats {
		level := "-"
		if s.Level != nil {
			level = "L" + strconv.Itoa(*s.Level)
		}
		member := s.Member
		if member == "" {
			member = "(vacant)"
		}
		fmt.Fprintf(w, "  %-12s %-20s %-4s %-13s [%s] %s\n", s.Role, member, level, orUnknown(s.Source), s.Action, s.Reason)
	}
	if rec.Cost != nil {
		c := rec.Cost
		fmt.Fprintf(w, "cost: tokens=%s (%s) money_usd=%s (%s) quota_percent=%s duration=%s (%s)\n",
			optInt64(c.Tokens), orNotKnown(c.TokensBasis), optFloat(c.Money), orNotKnown(c.MoneyBasis), optFloat(c.QuotaPercent), orDash(c.Duration), orNotKnown(c.DurationBasis))
	}
	for _, e := range rec.Evidence {
		if e.Kind == "board" {
			fmt.Fprintf(w, "evidence: %s %s (%s, %s) %s\n", e.Board, e.Link, e.Date, e.Licence, e.Detail)
		} else {
			fmt.Fprintf(w, "evidence: %s %s\n", e.Agent, e.Detail)
		}
	}
	for _, b := range rec.Brackets {
		ref := func(r *LeaderboardReference) string {
			if r == nil {
				return "none"
			}
			return fmt.Sprintf("%s score %g L%d", r.Model, r.Score, r.Level)
		}
		fmt.Fprintf(w, "bracket: %s on %s %s/%s release %s variant %s metric %s harness %s effort %s score %g; lower: %s; upper: %s\n", b.Target, b.Board, b.Area, b.Benchmark, b.Release, b.Variant, b.Metric, b.Harness, b.Effort, b.Score, ref(b.Lower), ref(b.Upper))
	}
	for _, wmsg := range rec.Warnings {
		fmt.Fprintln(w, "warning: "+wmsg)
	}
	for _, n := range rec.NextSteps {
		fmt.Fprintln(w, "next: "+n)
	}
	if rec.UndoID != "" {
		fmt.Fprintln(w, "undo id: "+rec.UndoID)
	}
}

func optInt64(v *int64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatInt(*v, 10)
}

func optFloat(v *float64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func orNotKnown(s string) string {
	if s == "" {
		return "not_known"
	}
	return s
}
