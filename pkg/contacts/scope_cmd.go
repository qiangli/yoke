package contacts

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/spf13/cobra"
)

func ownerCommand(cmd *cobra.Command, _ []string) error {
	if book.Agent(cmd.Context()) != "" {
		return errors.New("contacts: this command requires the local owner")
	}
	return nil
}

func scopeCommand(asJSON *bool) *cobra.Command {
	root := &cobra.Command{
		Use: "scope", Short: "Manage local agents' contact permissions",
		Long:              "Named agent rules take precedence over matching * defaults. Within one agent's rules, profile ID, email, circle, then * take precedence in that order. Circle rules use your local membership assignments from contacts sync.",
		PersistentPreRunE: ownerCommand,
	}
	root.AddCommand(&cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		rules, err := book.Rules()
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(rules)
		}
		for _, rule := range rules {
			if err := printRule(cmd, rule); err != nil {
				return err
			}
		}
		return nil
	}})
	for _, verb := range []string{"allow", "deny"} {
		root.AddCommand(&cobra.Command{Use: verb + " AGENT ACTION TARGET", Args: cobra.ExactArgs(3), RunE: func(cmd *cobra.Command, args []string) error {
			rule := book.Rule{Agent: args[0], Action: args[1], Target: args[2], Allow: verb == "allow"}
			if err := book.SetRule(rule); err != nil {
				return err
			}
			if *asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(rule)
			}
			return printRule(cmd, rule)
		}})
	}
	return root
}

func printRule(cmd *cobra.Command, rule book.Rule) error {
	decision := "deny"
	if rule.Allow {
		decision = "allow"
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", rule.Agent, rule.Action, rule.Target, decision)
	return err
}

func logCommand(asJSON *bool) *cobra.Command {
	var since string
	cmd := &cobra.Command{
		Use: "log", Short: "Read the owner's contact action log", Args: cobra.NoArgs, PreRunE: ownerCommand,
		RunE: func(cmd *cobra.Command, _ []string) error {
			at, err := book.ParseSince(since)
			if err != nil {
				return err
			}
			entries, err := book.Decisions(at)
			if err != nil {
				return err
			}
			if *asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(entries)
			}
			for _, entry := range entries {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\t%s\t%s\n",
					entry.Time.Format(time.RFC3339Nano), entry.Agent, entry.Action, entry.Contact, entry.Decision, entry.Route); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&since, "since", "", "show decisions at or after an RFC3339 timestamp, or within a duration")
	return cmd
}
