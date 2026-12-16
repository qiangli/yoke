package otelquery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/qiangli/yoke/pkg/telemetry"
	"github.com/spf13/cobra"
)

func NewCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "otel",
		Short:         "Query OTEL telemetry with bounded agent-readable summaries",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	AddCommands(root)
	return root
}

func AddCommands(root *cobra.Command) {
	root.SilenceUsage = true
	root.SilenceErrors = true
	opts := Options{BaseURL: "", Since: time.Hour}
	root.PersistentFlags().StringVar(&opts.BaseURL, "url", "", "OTEL query proxy URL (default BASHY_OTEL_QUERY_URL or http://127.0.0.1:31415)")
	root.PersistentFlags().BoolVar(&opts.JSON, "json", false, "emit JSON schema "+SchemaVersion)
	query := &cobra.Command{
		Use:   "query",
		Short: "Agent-facing OTEL query verbs",
	}
	query.AddCommand(durationsCmd(&opts))
	root.AddCommand(query)
	query.AddCommand(holdsCmd(&opts))
	query.AddCommand(marksCmd(&opts))
	query.AddCommand(&cobra.Command{
		Use:   "history",
		Short: "Summarize local command and stage spans from the bounded spool",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rows, err := telemetry.ReadHistory()
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"schema_version": "bashy-stage-history-v1", "rows": telemetry.SummarizeHistory(rows)})
		},
	})
	var removeCommand string
	remove := &cobra.Command{Use: "history-remove", Short: "Remove local history for one removed registered app", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			n, err := telemetry.RemoveCommandHistory(removeCommand)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"removed": n})
		},
	}
	remove.Flags().StringVar(&removeCommand, "command", "", "registered apps command")
	root.AddCommand(remove)
	var stageCommand, stageVerb, stageName, stageDoor string
	var stageMS int64
	var stageStatus int
	var stageTimeout bool
	var counts telemetry.StageCounts
	stage := &cobra.Command{Use: "stage", Short: "Record a named skill stage using safe numeric attributes", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if stageCommand == "" || stageVerb == "" || stageName == "" {
				return fmt.Errorf("stage needs --command, --verb and --name")
			}
			return telemetry.RecordStage(telemetry.StageContext(cmd.Context()), stageCommand, stageVerb, stageName, stageDoor, time.Duration(stageMS)*time.Millisecond, stageStatus, stageTimeout, counts)
		},
	}
	stage.Flags().StringVar(&stageCommand, "command", "", "registered command")
	stage.Flags().StringVar(&stageVerb, "verb", "", "command verb")
	stage.Flags().StringVar(&stageName, "name", "", "declared stage name")
	stage.Flags().StringVar(&stageDoor, "door", "", "door identifier")
	stage.Flags().Int64Var(&stageMS, "duration-ms", 0, "stage duration in milliseconds")
	stage.Flags().IntVar(&stageStatus, "exit-status", 0, "stage exit status")
	stage.Flags().BoolVar(&stageTimeout, "timeout", false, "stage timed out")
	stage.Flags().IntVar(&counts.Requests, "requests", 0, "requests sent")
	stage.Flags().IntVar(&counts.Candidates, "candidates", 0, "candidates found")
	stage.Flags().IntVar(&counts.CacheHits, "cache-hits", 0, "cache hits")
	stage.Flags().IntVar(&counts.BuildsStarted, "builds-started", 0, "builds started")
	stage.Flags().IntVar(&counts.BuildsPassed, "builds-passed", 0, "builds passed")
	stage.Flags().IntVar(&counts.BuildsRegistered, "builds-registered", 0, "builds registered")
	root.AddCommand(stage)
	root.AddCommand(&cobra.Command{Use: "stages", Short: "Record bounded JSON lines of completed skill stages", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var events []struct {
				Command     string                `json:"command"`
				Verb        string                `json:"verb"`
				Stage       string                `json:"stage"`
				Door        string                `json:"door"`
				DurationMS  int64                 `json:"duration_ms"`
				ExitStatus  int                   `json:"exit_status"`
				Timeout     bool                  `json:"timeout"`
				EndUnixNano int64                 `json:"end_unix_nano"`
				Counts      telemetry.StageCounts `json:"counts"`
			}
			data, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), (64<<10)+1))
			if err != nil {
				return err
			}
			if len(data) > 64<<10 {
				return fmt.Errorf("stage report exceeds 64 KiB")
			}
			if err = json.Unmarshal(data, &events); err != nil {
				return err
			}
			if len(events) > 256 {
				return fmt.Errorf("too many stage reports")
			}
			ctx := telemetry.StageContext(cmd.Context())
			for _, ev := range events {
				end := time.Unix(0, ev.EndUnixNano)
				if ev.EndUnixNano == 0 {
					end = time.Now()
				}
				if err = telemetry.RecordStageAt(ctx, ev.Command, ev.Verb, ev.Stage, ev.Door, time.Duration(ev.DurationMS)*time.Millisecond, ev.ExitStatus, ev.Timeout, ev.Counts, end); err != nil {
					return err
				}
			}
			return nil
		},
	})
	addQuestionCommands(query, &opts)
	addQuestionCommands(root, &opts)
}

func addQuestionCommands(parent *cobra.Command, opts *Options) {
	var flowSprint string
	parent.AddCommand(sinceCmd("guessed", "Show decisions that ran on guessed or estimated values", opts, func(ctx context.Context) (Envelope, error) {
		return NewClient(opts.BaseURL).Guessed(ctx, *opts)
	}))
	parent.AddCommand(sinceCmd("bounds", "Show limits that actually bound execution", opts, func(ctx context.Context) (Envelope, error) {
		return NewClient(opts.BaseURL).Bounds(ctx, *opts)
	}))
	parent.AddCommand(sinceCmd("failed", "Show failed exec spans grouped by command and cwd", opts, func(ctx context.Context) (Envelope, error) {
		return NewClient(opts.BaseURL).Failed(ctx, *opts)
	}))
	cost := &cobra.Command{
		Use:   "cost",
		Short: "Show LLM token and cost totals",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := NewClient(opts.BaseURL).Cost(cmd.Context(), *opts)
			return render(cmd.OutOrStdout(), cmd.ErrOrStderr(), env, err, opts.JSON)
		},
	}
	cost.Flags().BoolVar(&opts.Suspect, "suspect", false, "show only costs with pricing.known=false")
	parent.AddCommand(cost)
	parent.AddCommand(&cobra.Command{
		Use:   "why-slow TRACE_ID",
		Short: "Explain where one trace spent wall-clock time",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := NewClient(opts.BaseURL).WhySlow(cmd.Context(), args[0], *opts)
			return render(cmd.OutOrStdout(), cmd.ErrOrStderr(), env, err, opts.JSON)
		},
	})
	flow := &cobra.Command{
		Use:   "flow",
		Short: "Show per-story review wait and dispatch-to-merged from sprint events",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			rep, err := NewClient(opts.BaseURL).Flow(cmd.Context(), flowSprint, opts.Since)
			if err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "otel query: %v\n", err)
				return printedError{err: err}
			}
			if opts.JSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(rep)
			}
			for _, st := range rep.Stories {
				review, merged := "-", "-"
				if st.ReviewWait != nil {
					review = st.ReviewWait.Round(time.Second).String()
				} else if st.Submitted && !st.Accepted {
					review = "waiting"
				}
				if st.DispatchToMerged != nil {
					merged = st.DispatchToMerged.Round(time.Second).String()
				}
				fmt.Fprintf(cmd.OutOrStdout(), "story %s review-wait=%s dispatch-to-merged=%s\n",
					st.Story, review, merged)
			}
			return nil
		},
	}
	flow.Flags().StringVar(&flowSprint, "sprint", "", "sprint number to report on")
	parent.AddCommand(flow)
}

func sinceCmd(use, short string, opts *Options, run func(context.Context) (Envelope, error)) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := run(cmd.Context())
			return render(cmd.OutOrStdout(), cmd.ErrOrStderr(), env, err, opts.JSON)
		},
	}
	cmd.Flags().DurationVar(&opts.Since, "since", time.Hour, "lookback window")
	return cmd
}

func render(stdout, stderr io.Writer, env Envelope, err error, asJSON bool) error {
	if err != nil {
		fmt.Fprintf(stderr, "otel query: %v\n", err)
		return printedError{err: err}
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(env)
	}
	fmt.Fprintln(stdout, env.Summary)
	for _, item := range env.Items {
		printItem(stdout, item)
	}
	if env.Trace != nil {
		fmt.Fprintf(stdout, "trace %s: %.0fms total; %.0fms bound waits; %.0fms work\n",
			env.Trace.TraceID, env.Trace.DurationMS, env.Trace.BoundWaitMS, env.Trace.WorkMS)
	}
	return nil
}

type printedError struct {
	err error
}

func (e printedError) Error() string { return e.err.Error() }
func (e printedError) Unwrap() error { return e.err }

func ErrorAlreadyPrinted(err error) bool {
	_, ok := err.(printedError)
	return ok
}

func printItem(w io.Writer, item SummaryItem) {
	switch {
	case item.Command != "":
		fmt.Fprintf(w, "%dx %s exit %s in %s", item.Count, item.Command, item.ExitCode, item.CWD)
	case item.Kind != "":
		fmt.Fprintf(w, "%dx %s limit=%s actual=%s", item.Count, item.Kind, item.Limit, item.Actual)
	case item.Source != "":
		fmt.Fprintf(w, "%dx %s %s amount=%s", item.Count, item.Source, item.ValueName, item.Amount)
	case item.CostUSD != 0 || item.Tokens != 0:
		fmt.Fprintf(w, "%s cost=$%.4f tokens=%.0f pricing_known=%s", item.Model, item.CostUSD, item.Tokens, item.PricingKnown)
	default:
		fmt.Fprintf(w, "%dx %s", item.Count, item.Key)
	}
	if item.TraceID != "" {
		fmt.Fprintf(w, " trace=%s", item.TraceID)
	}
	if item.DurationMS != 0 {
		fmt.Fprintf(w, " duration=%.0fms", item.DurationMS)
	}
	fmt.Fprintln(w)
}

func Execute(args []string) int {
	cmd := NewCommand()
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		return 1
	}
	return 0
}

func Main() {
	os.Exit(Execute(os.Args[1:]))
}
