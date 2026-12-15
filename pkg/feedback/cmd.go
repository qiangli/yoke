package feedback

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/feedback/feedbackwire"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/todo"
)

// NewFeedbackCmd builds the feedback command for the client's CLI.
func NewFeedbackCmd() *cobra.Command {
	root := &cobra.Command{Use: "feedback", Short: "File requests and manage local defect feedback"}
	for _, action := range []string{"ls", "show", "off", "on", "status"} {
		cmd := &cobra.Command{Use: action, Args: cobra.NoArgs}
		switch action {
		case "ls", "show":
			var asJSON bool
			cmd.Flags().BoolVar(&asJSON, "json", false, "Print JSON")
			if action == "show" {
				cmd.Use = "show SIG"
				cmd.Args = cobra.ExactArgs(1)
			}
			cmd.RunE = func(cmd *cobra.Command, args []string) error {
				dir, err := directory()
				if err != nil {
					return err
				}
				outbox := filepath.Join(dir, "outbox")
				out := cmd.OutOrStdout()
				if len(args) == 1 {
					sig := args[0]
					if !feedbackwire.ValidSignature(sig) {
						return errors.New("expected a 16-digit hexadecimal signature")
					}
					r, err := readRecord(filepath.Join(outbox, sig+".json"))
					if errors.Is(err, os.ErrNotExist) {
						r, err = readRecord(filepath.Join(outbox, "pending", sig+".json"))
					}
					if err != nil {
						return err
					}
					enc := json.NewEncoder(out)
					if !asJSON {
						enc.SetIndent("", "  ")
					}
					return enc.Encode(r)
				}
				records, err := pendingRecords(outbox)
				if err != nil {
					return err
				}
				if asJSON {
					return json.NewEncoder(out).Encode(records)
				}
				for _, r := range records {
					if _, err := fmt.Fprintf(out, "%s\t%d\t%s\n", r.Signature, r.Count, r.Verb); err != nil {
						return err
					}
				}
				return nil
			}
		case "status":
			days := cmd.Flags().Int("days", 7, "Report loop measures for the last N days")
			asJSON := cmd.Flags().Bool("json", false, "Print JSON (includes the loop measures)")
			withLoop := cmd.Flags().Bool("loop", false, "Add the feedback loop measures: items in, reopened, closed, time to close, approvals by precedent/agent/person, repeat questions")
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				dir, err := directory()
				if err != nil {
					return err
				}
				status := "off"
				if enabled(dir) {
					status = "on"
				}
				pending, err := pendingRecords(filepath.Join(dir, "outbox"))
				if err != nil {
					return err
				}
				sent, err := os.ReadDir(filepath.Join(dir, "sent"))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				if !*withLoop && !*asJSON {
					// The default text stays exactly as before: agents and
					// scripts read it.
					_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\npending: %d\nsent: %d\n", status, len(pending), len(sent))
					return err
				}
				if *days < 1 || *days > int((1<<63-1)/(24*time.Hour)) {
					return fmt.Errorf("invalid --days %d: run bashy feedback status --loop --days 7", *days)
				}
				now := time.Now()
				loop, err := measureLoop(now.Add(-time.Duration(*days)*24*time.Hour), now)
				if err != nil {
					return err
				}
				if *asJSON {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{
						"status": status, "pending": len(pending), "sent": len(sent), "loop": loop,
					})
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\npending: %d\nsent: %d\nloop (last %d days):\n", status, len(pending), len(sent), *days)
				if err == nil {
					err = loop.writeText(cmd.OutOrStdout())
				}
				return err
			}
		case "off", "on":
			cmd.RunE = func(_ *cobra.Command, _ []string) error {
				dir, err := directory()
				if err != nil {
					return err
				}
				path := filepath.Join(dir, "off")
				if action == "on" {
					err := os.Remove(path)
					if errors.Is(err, os.ErrNotExist) {
						return nil
					}
					return err
				}
				if err := os.MkdirAll(dir, 0o700); err != nil {
					return err
				}
				f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
				if errors.Is(err, os.ErrExist) {
					return nil
				}
				if err != nil {
					return err
				}
				return f.Close()
			}
		}
		root.AddCommand(cmd)
	}
	root.AddCommand(newRequestCmd())
	return root
}

func newRequestCmd() *cobra.Command {
	var kind, ref, source, tier, signature, app string
	var count int
	cmd := &cobra.Command{
		Use:   "request TEXT",
		Short: "File a bug, feature or runtime report as one deduplicated issue",
		Long: "request files one report through the issue intake: an item whose id derives from\n" +
			"--signature (or the text), so a repeat raises its count instead of adding an item.\n" +
			"An aggregate source (a maintainer feed) passes --count, the number it has seen.\n" +
			"--app files into a shaped app's own issue list; otherwise the current list.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch kind {
			case issue.KindBug, issue.KindFeature, "runtime":
			default:
				return fmt.Errorf("feedback request: --kind must be bug, feature or runtime")
			}
			switch tier {
			case "visitor", "member", "owner":
			default:
				return fmt.Errorf("feedback request: --tier must be visitor, member or owner")
			}
			if count < 0 {
				return fmt.Errorf("feedback request: --count must not be negative")
			}
			if strings.ContainsAny(app, `/\`) || app == "." || app == ".." {
				return fmt.Errorf("feedback request: --app must be one app name, got %q", app)
			}
			reporter, err := bus.ResolveAuthoredActor("")
			if err != nil {
				return err
			}
			var store *issue.Store
			var labels []string
			if app != "" {
				store = todo.AppStore("", app)
			} else if source == issue.BashySourceLabel {
				labels = []string{issue.BashySourceLabel}
				store, err = todo.UserStore("")
			} else {
				store, _, err = todo.ResolveStore(reporter, false, false, "")
			}
			if err != nil {
				return err
			}
			filed, err := issue.File(cmd.Context(), store, issue.Issue{
				Source: source, Kind: kind, Text: args[0], Reporter: reporter, Tier: tier,
				Ref: ref, Signature: signature, Count: count, App: app, Labels: labels,
			})
			if filed.ID == "" {
				return err
			}
			if _, werr := fmt.Fprintln(cmd.OutOrStdout(), filed.ID); werr != nil {
				return werr
			}
			return err // a routing failure is reported after the id is printed
		},
	}
	cmd.Flags().StringVar(&kind, "kind", issue.KindFeature, "report kind: bug, feature or runtime (runtime files p0)")
	cmd.Flags().StringVar(&ref, "ref", "", "source reference (todo:ID names the parent in this list and records its depth plus one)")
	cmd.Flags().StringVar(&source, "source", "cli", "what filed it, for the item's origin (feedback:SOURCE)")
	cmd.Flags().StringVar(&tier, "tier", "owner", "reporter tier: visitor, member or owner")
	cmd.Flags().StringVar(&signature, "signature", "", "deduplication key (default: the normalized text)")
	cmd.Flags().IntVar(&count, "count", 0, "at least this many reports (an aggregate source's count)")
	cmd.Flags().StringVar(&app, "app", "", "file into this shaped app's issue list (bashy todo --app APP)")
	return cmd
}

func pendingRecords(outbox string) ([]Record, error) {
	active, err := list(outbox)
	if err != nil {
		return nil, err
	}
	frozen, err := list(filepath.Join(outbox, "pending"))
	if err != nil {
		return nil, err
	}
	return append(active, frozen...), nil
}

func list(outbox string) ([]Record, error) {
	records := make([]Record, 0)
	entries, err := os.ReadDir(outbox)
	if errors.Is(err, os.ErrNotExist) {
		return records, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		sig, ok := recordFileSignature(entry.Name())
		if !ok {
			continue
		}
		r, err := readOutboxRecord(outbox, sig)
		if errors.Is(err, os.ErrNotExist) {
			// A concurrent drain can move the record after ReadDir.
			continue
		}
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, nil
}

func recordFileSignature(name string) (string, bool) {
	sig, ok := strings.CutSuffix(name, ".json")
	return sig, ok && feedbackwire.ValidSignature(sig)
}

func readOutboxRecord(outbox, sig string) (Record, error) {
	record, err := readRecord(filepath.Join(outbox, sig+".json"))
	if err == nil && record.Signature != sig {
		return Record{}, errors.New("feedback record signature does not match its filename")
	}
	return record, err
}
