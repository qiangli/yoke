package ask

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

//go:embed testdata/rules.example.yaml
var exampleRulesYAML string

type rulesShowView struct {
	Path   string        `json:"path"`
	Rules  []Rule        `json:"rules"`
	Triage TriageSection `json:"triage"`
}

type rulesCheckView struct {
	Allowed bool   `json:"allowed"`
	RuleID  string `json:"rule_id"`
	Cause   string `json:"cause"`
	Path    string `json:"path"`
}

func displayRulesPath(p string) string {
	if p == "" {
		return "none"
	}
	return p
}

func rulesPathInForce(app string) (string, error) {
	if app != "" && !validAppName(app) {
		return "", fmt.Errorf("approve rules: app %q is not a plain name — name the app as one path component, e.g. the directory under shape/", app)
	}
	for _, p := range rulesCandidates(app) {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		} else if err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("approve rules: reading %s: %w — check the file is readable and retry", p, err)
		}
	}
	return "", nil
}

func newApproveRulesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rules",
		Short: "inspect and check the owner rules in force for an app",
		Long: `rules exposes the owner rules a delegated allow is checked against.

The steward reads supervise in $BASHY_HOME/approve-rules.yaml (default ~/.bashy/approve-rules.yaml).
  supervise: {priority: p1, max_depth: 2, root_sprints: 3, failures: 3}
A matching owner rule or pending owner decision keeps a fix parked.

  bashy approve rules path APP
  bashy approve rules show APP [--json]
  bashy approve rules check APP --kind K [--tier T] [--source S] [--label L]... [--field f=v:u]... [--json]
  bashy approve rules init APP`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return c.Help()
		},
	}
	cmd.AddCommand(newApproveRulesPathCmd(), newApproveRulesShowCmd(), newApproveRulesCheckCmd(), newApproveRulesInitCmd())
	return cmd
}

func newApproveRulesPathCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "path APP",
		Short: "print the rules file in force for APP (per-app, else host default, else none)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			p, err := rulesPathInForce(args[0])
			if err != nil {
				return err
			}
			fmt.Fprintln(c.OutOrStdout(), displayRulesPath(p))
			return nil
		},
	}
}

func newApproveRulesShowCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show APP",
		Short: "print the parsed rules and triage section in force for APP",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			rf, path, err := LoadRules(args[0])
			if err != nil {
				return err
			}
			view := rulesShowView{Path: path, Rules: []Rule{}, Triage: TriageSection{Park: []ParkEntry{}}}
			if rf != nil {
				view.Rules = rf.Rules
				if view.Rules == nil {
					view.Rules = []Rule{}
				}
				view.Triage = rf.Triage
				if view.Triage.Park == nil {
					view.Triage.Park = []ParkEntry{}
				}
			}
			w := c.OutOrStdout()
			if asJSON {
				return json.NewEncoder(w).Encode(view)
			}
			fmt.Fprintf(w, "path: %s\n", displayRulesPath(view.Path))
			if len(view.Rules) == 0 {
				fmt.Fprintln(w, "rules: none")
			}
			for _, r := range view.Rules {
				fmt.Fprintf(w, "rule: %s allow=%s", r.ID, r.Allow)
				if r.Match.Kind != "" {
					fmt.Fprintf(w, " kind=%s", r.Match.Kind)
				}
				if r.Match.Tier != "" {
					fmt.Fprintf(w, " tier=%s", r.Match.Tier)
				}
				if r.Match.Source != "" {
					fmt.Fprintf(w, " source=%s", r.Match.Source)
				}
				if len(r.Match.Labels) > 0 {
					fmt.Fprintf(w, " labels=%s", strings.Join(r.Match.Labels, ","))
				}
				if r.Limit != nil {
					fmt.Fprintf(w, " limit=%s<=%v %s", r.Limit.Field, r.Limit.Max, r.Limit.Unit)
				}
				fmt.Fprintln(w)
			}
			fmt.Fprintf(w, "triage: runtime=%s bug=%s feature=%s", view.Triage.Runtime, view.Triage.Bug, view.Triage.Feature)
			if len(view.Triage.Park) > 0 {
				parts := make([]string, 0, len(view.Triage.Park))
				for _, p := range view.Triage.Park {
					parts = append(parts, p.Tier+"/"+p.Kind)
				}
				fmt.Fprintf(w, " park=%s", strings.Join(parts, ","))
			}
			fmt.Fprintln(w)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

func newApproveRulesCheckCmd() *cobra.Command {
	var kind, tier, source string
	var labels, fields []string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "check APP --kind K [--tier T] [--source S] [--label L]... [--field f=v:u]...",
		Short: "run the owner rules against a synthetic request (exit 0 for a valid query)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			app := args[0]
			if strings.TrimSpace(kind) == "" {
				return fmt.Errorf("approve rules check: --kind is required — name the request kind to check, e.g. --kind approval")
			}
			var fvs []FieldValue
			for _, fs := range fields {
				fv, err := ParseFieldValue(fs)
				if err != nil {
					return err
				}
				fvs = append(fvs, fv)
			}
			rf, path, err := LoadRules(app)
			if err != nil {
				return err
			}
			req := Request{
				Kind: KindApproval,
				Approval: &Approval{
					Source: source,
					Need: &Need{
						Kind:   kind,
						Tier:   strings.ToLower(strings.TrimSpace(tier)),
						Labels: normTags(labels),
						Fields: fvs,
						App:    app,
					},
				},
			}
			// Drop empty labels produced by normTags on empty input slices;
			// normTags on nil yields empty non-nil, which matches no rule
			// label requirement incorrectly only if empty strings present.
			// Filter them to mirror RaiseNeed validation.
			filtered := req.Approval.Need.Labels[:0]
			for _, l := range req.Approval.Need.Labels {
				if l != "" {
					filtered = append(filtered, l)
				}
			}
			req.Approval.Need.Labels = filtered
			v := rf.evaluate(req)
			view := rulesCheckView{Allowed: v.allowed, RuleID: v.ruleID, Cause: v.cause, Path: path}
			if view.Allowed && view.Cause != "" {
				// evaluate only sets cause on refusal; keep defensive.
				view.Cause = v.cause
			}
			w := c.OutOrStdout()
			if asJSON {
				return json.NewEncoder(w).Encode(view)
			}
			fmt.Fprintf(w, "allowed: %v\n", view.Allowed)
			fmt.Fprintf(w, "rule_id: %s\n", view.RuleID)
			if view.Cause != "" {
				fmt.Fprintf(w, "cause: %s\n", view.Cause)
			}
			fmt.Fprintf(w, "path: %s\n", displayRulesPath(view.Path))
			return nil
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "request kind to check (required)")
	cmd.Flags().StringVar(&tier, "tier", "", "request tier")
	cmd.Flags().StringVar(&source, "source", "", "request source")
	cmd.Flags().StringArrayVar(&labels, "label", nil, "a declared label (repeatable)")
	cmd.Flags().StringArrayVar(&fields, "field", nil, "a declared numeric field as field=value:unit (repeatable)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

func newApproveRulesInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "init APP",
		Short: "write the commented example rules to APP's per-app path (refuses to overwrite)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			app := args[0]
			if !validAppName(app) {
				return fmt.Errorf("approve rules: app %q is not a plain name — name the app as one path component, e.g. the directory under shape/", app)
			}
			path := filepath.Join(bashyHome(), "shape", app, "rules.yaml")
			if _, err := os.Stat(path); err == nil {
				return fmt.Errorf("approve rules: %s already exists — refusing to overwrite; edit that file or remove it first and retry", path)
			} else if err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("approve rules: reading %s: %w — check the file is readable and retry", path, err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return fmt.Errorf("approve rules: creating %s: %w — check the bashy home is writable and retry", filepath.Dir(path), err)
			}
			if err := os.WriteFile(path, []byte(exampleRulesYAML), 0o600); err != nil {
				return fmt.Errorf("approve rules: writing %s: %w — check the bashy home is writable and retry", path, err)
			}
			fmt.Fprintln(c.OutOrStdout(), path)
			return nil
		},
	}
}
