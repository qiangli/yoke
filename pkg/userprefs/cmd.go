package userprefs

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// CallerGate is an optional host hook checked before reading or modifying
// preferences (for example, refusing non-owner gateway callers).
type CallerGate func() error

// NewCmd builds `bashy prefs` for reading and updating the person's open
// preference record, with --json on every action so CLI and MCP share it.
func NewCmd(gate ...CallerGate) *cobra.Command {
	var checkCaller CallerGate
	if len(gate) > 0 {
		checkCaller = gate[0]
	}
	guard := func() error {
		if checkCaller != nil {
			return checkCaller()
		}
		return nil
	}

	var listJSON bool
	cmd := &cobra.Command{
		Use:   "prefs",
		Short: "Show or set your personal preferences across all agents",
		Long: `Keep one open record of your preferences on this computer.
Well-known names (language, time_zone, working_hours, quiet_time) have
conservative defaults shown as "assumed" until you set them. Any short
name is accepted for custom preferences (for example: reports "as a table").`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := guard(); err != nil {
				return err
			}
			return runList(c.OutOrStdout(), listJSON)
		},
	}
	cmd.CompletionOptions.DisableDefaultCmd = true
	cmd.Flags().BoolVar(&listJSON, "json", false, "emit preferences as JSON")

	cmd.AddCommand(
		newListCmd(guard),
		newGetCmd(guard),
		newSetCmd(guard),
		newForgetCmd(guard),
	)
	return cmd
}

func newListCmd(guard CallerGate) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all resolved preferences (with assumed defaults)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := guard(); err != nil {
				return err
			}
			return runList(c.OutOrStdout(), asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit preferences as JSON")
	return cmd
}

func runList(w io.Writer, asJSON bool) error {
	view, err := Resolve("")
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(w).Encode(view)
	}
	for _, e := range view.Entries {
		if e.By != "" && e.How != HowAssumed {
			fmt.Fprintf(w, "%s\t%s\t(%s, by %s)\n", e.Name, e.Value, e.How, e.By)
		} else {
			fmt.Fprintf(w, "%s\t%s\t(%s)\n", e.Name, e.Value, e.How)
		}
	}
	return nil
}

func newGetCmd(guard CallerGate) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "get NAME",
		Aliases: []string{"show"},
		Short:   "Show one preference by name",
		Args:    cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := guard(); err != nil {
				return err
			}
			entry, found, err := Get("", args[0])
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("prefs: %q is not set", args[0])
			}
			if asJSON {
				return json.NewEncoder(c.OutOrStdout()).Encode(struct {
					SchemaVersion string `json:"schema_version"`
					Entry         Entry  `json:"entry"`
				}{SchemaVersion, entry})
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "%s\t%s\t(%s)\n", entry.Name, entry.Value, entry.How)
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit preference as JSON")
	return cmd
}

func newSetCmd(guard CallerGate) *cobra.Command {
	var noticed, asJSON bool
	var source, by string
	cmd := &cobra.Command{
		Use:   "set NAME VALUE...",
		Short: "Set a preference (asked by default, or --noticed)",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			if err := guard(); err != nil {
				return err
			}
			who := strings.TrimSpace(by)
			if who == "" && noticed {
				if a := strings.TrimSpace(os.Getenv("BASHY_AGENT")); a != "" {
					who = a
				}
			}
			res, err := Set(SetOptions{
				Name:    args[0],
				Value:   strings.Join(args[1:], " "),
				Noticed: noticed,
				Source:  source,
				By:      who,
			})
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(c.OutOrStdout()).Encode(struct {
					SchemaVersion string `json:"schema_version"`
					OK            bool   `json:"ok"`
					Entry         Entry  `json:"entry"`
					Notice        string `json:"notice,omitempty"`
				}{SchemaVersion, true, res.Entry, res.Notice})
			}
			if res.Notice != "" {
				_, err = fmt.Fprintln(c.OutOrStdout(), res.Notice)
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "%s: %s (%s)\n", res.Entry.Name, res.Entry.Value, res.Entry.How)
			return err
		},
	}
	cmd.Flags().BoolVar(&noticed, "noticed", false, "mark as noticed from the person's message rather than explicitly asked")
	cmd.Flags().StringVar(&source, "from", "person", "where the preference came from (only the person's own messages are allowed)")
	cmd.Flags().StringVar(&by, "by", "", "who recorded this preference")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit result as JSON")
	return cmd
}

func newForgetCmd(guard CallerGate) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "forget NAME",
		Aliases: []string{"rm", "unset", "delete"},
		Short:   "Forget a saved preference (well-known ones revert to assumed)",
		Args:    cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if err := guard(); err != nil {
				return err
			}
			removed, key, err := Forget("", args[0])
			if err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(c.OutOrStdout()).Encode(struct {
					SchemaVersion string `json:"schema_version"`
					OK            bool   `json:"ok"`
					Name          string `json:"name"`
					Removed       bool   `json:"removed"`
				}{SchemaVersion, true, key, removed})
			}
			if !removed {
				_, err = fmt.Fprintf(c.OutOrStdout(), "%s was not set.\n", key)
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "Forgot %s.\n", key)
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit result as JSON")
	return cmd
}
