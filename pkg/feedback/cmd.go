package feedback

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/pkg/bus"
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
					if !validSignature(sig) {
						return errors.New("expected a 16-digit hexadecimal signature")
					}
					r, err := readRecord(filepath.Join(outbox, sig+".json"))
					if err != nil {
						return err
					}
					enc := json.NewEncoder(out)
					if !asJSON {
						enc.SetIndent("", "  ")
					}
					return enc.Encode(r)
				}
				records, err := list(outbox)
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
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				status := "off"
				if Enabled() {
					status = "on"
				}
				_, err := fmt.Fprintln(cmd.OutOrStdout(), status)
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
	var kind, ref string
	cmd := &cobra.Command{
		Use:   "request TEXT",
		Short: "File a bug or feature request",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if kind != issue.KindBug && kind != issue.KindFeature {
				return fmt.Errorf("feedback request: --kind must be bug or feature")
			}
			reporter, err := bus.ResolveAuthoredActor("")
			if err != nil {
				return err
			}
			store, _, err := todo.ResolveStore(reporter, false, false, "")
			if err != nil {
				return err
			}
			filed, err := issue.File(cmd.Context(), store, issue.Issue{
				Source: "cli", Kind: kind, Text: args[0], Reporter: reporter, Tier: "owner", Ref: ref,
			})
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), filed.ID)
			return err
		},
	}
	cmd.Flags().StringVar(&kind, "kind", issue.KindFeature, "Request kind (bug or feature)")
	cmd.Flags().StringVar(&ref, "ref", "", "Source reference")
	return cmd
}

func validSignature(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 16 && err == nil && strings.ToLower(s) == s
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
		sig, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !validSignature(sig) {
			continue
		}
		r, err := readRecord(filepath.Join(outbox, entry.Name()))
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, nil
}
