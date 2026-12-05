package team

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/role"
)

type refusal struct{ cause, fix string }

func (e *refusal) Error() string { return "team: " + e.cause + "\n  fix: " + e.fix }

func refuse(fix, format string, args ...any) error {
	return &refusal{cause: fmt.Sprintf(format, args...), fix: fix}
}

func quote(arg string) string {
	if addressLabel.MatchString(arg) {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
}

type caller struct {
	name     string
	instance string
	person   bool
}

func currentCaller(write bool) (caller, error) {
	ref, identified := principal.NewResolver(fleet.New(), principal.Env{}).Self()
	id, instance := principal.SelfInstanceUUID()
	if !instance && identified && ref.Kind == principal.KindAgent {
		id, instance = bus.ExplicitInstanceID(ref.Name)
	}
	actor := caller{name: ref.Name, instance: id}
	if !instance && (!identified || ref.Kind == principal.KindPerson) {
		// A person stamp must not mask an agent launcher or harness.
		_, harness := fleet.DetectTool()
		declared := false
		for _, key := range []string{"BASHY_AGENT_ID", "BASHY_AGENT", "WEAVE_AGENT"} {
			declared = declared || strings.TrimSpace(os.Getenv(key)) != ""
		}
		actor.person = !harness && !declared
	}
	if !write || actor.person {
		return actor, nil
	}
	var as string
	if instance {
		as = "instance/" + id
	} else if identified && ref.Kind == principal.KindAgent {
		as = ref.Name
	} else if ref.Kind == principal.KindPerson {
		return caller{}, refuse("bashy agent whoami", "an agent context cannot write under a person principal")
	} else {
		return caller{}, refuse("bashy agent whoami", "the caller has no agent identity")
	}
	name, err := bus.ResolveAuthoredActor(as)
	if err != nil {
		return caller{}, refuse("bashy agent whoami", "authenticate %q: %v", as, err)
	}
	actor.name = name
	return actor, nil
}

// NewTeamCmd constructs the CLI and its Cobra argument schema for the host.
func NewTeamCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use: "team", Short: "Read and manage the host's chain of command",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 0 {
				return refuse("bashy team --help", "unknown verb %q", args[0])
			}
			return cmd.Help()
		},
	}
	cmd.PersistentFlags().BoolVar(&jsonOut, "json", false, "emit JSON")
	cmd.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return refuse(commandHelp(cmd), "%v", err)
	})
	cmd.AddCommand(newChainCmd(&jsonOut), newShowCmd(&jsonOut))
	for _, verb := range []string{"add", "set", "rm", "assign", "vacate"} {
		cmd.AddCommand(newWriteCmd(verb, &jsonOut))
	}
	return cmd
}

func commandHelp(cmd *cobra.Command) string {
	if cmd.Name() == "team" {
		return "bashy team --help"
	}
	return "bashy team " + cmd.Name() + " --help"
}

func argsExactly(n int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) != n {
			return refuse(commandHelp(cmd), "%s expects %d positional arguments", cmd.Name(), n)
		}
		return nil
	}
}

func loadGraph() (graph, error) {
	path, err := storePath()
	if err != nil {
		return nil, refuse("bashy inspect", "locate the Bashy home: %v", err)
	}
	r, err := load(path)
	if err != nil {
		return nil, refuse("bashy ls -l "+quote(path), "read the team store: %v", err)
	}
	now := time.Now()
	fixed, err := spine(now, r)
	if err != nil {
		return nil, err
	}
	return fixed.withCustom(r, now), nil
}

func newChainCmd(jsonOut *bool) *cobra.Command {
	var from string
	cmd := &cobra.Command{
		Use: "chain", Short: "Follow a reporting line to the owner", Args: argsExactly(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			g, err := loadGraph()
			if err != nil {
				return err
			}
			label := normalizeLabel(from)
			if label == "" {
				actor, _ := currentCaller(false)
				label = g.callerRole(actor)
			}
			path, err := g.walk(label, "owner")
			if err != nil {
				fix := "bashy team show"
				if entry, exists := g[label]; exists && !reserved(entry.Label) {
					fix = "bashy team set " + label + " --reports-to steward"
				}
				return refuse(fix, "%s: %v", label, err)
			}
			if *jsonOut {
				return writeJSON(cmd, path)
			}
			for _, entry := range path {
				fmt.Fprintln(cmd.OutOrStdout(), seatLine(entry))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "start at this role")
	return cmd
}

func newShowCmd(jsonOut *bool) *cobra.Command {
	var filter string
	cmd := &cobra.Command{
		Use: "show", Short: "Show roles and point totals by scope", Args: argsExactly(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			g, err := loadGraph()
			if err != nil {
				return err
			}
			scope := normalizeLabel(filter)
			if scope != "" && !validScope(scope) {
				return refuse("bashy team show", "invalid scope %q", filter)
			}
			out := struct {
				Roles        []Link           `json:"roles"`
				BudgetTotals map[string]int64 `json:"budget_totals"`
			}{Roles: []Link{}, BudgetTotals: map[string]int64{}}
			parents := make(map[string]bool, len(g))
			for _, entry := range g {
				parents[entry.ReportsTo] = true
			}
			for _, key := range sortedLabels(g) {
				entry := g[key]
				if scope != "" && scope != entry.Scope {
					continue
				}
				// The board keeps a conductor seat for every sprint ever made.
				// A vacant one with nothing under it says nothing about the
				// team, so the full view leaves it out; --scope sprint:N still
				// shows it.
				if scope == "" && strings.HasPrefix(key, "conductor:") &&
					entry.Liveness == role.LivenessVacant && !parents[key] {
					continue
				}
				out.Roles = append(out.Roles, entry)
				if entry.Budget != nil {
					out.BudgetTotals[entry.Scope] += int64(*entry.Budget)
				}
			}
			if *jsonOut {
				return writeJSON(cmd, out)
			}
			w := cmd.OutOrStdout()
			for _, entry := range out.Roles {
				line := fmt.Sprintf("%s  [%s]", seatLine(entry), entry.Scope)
				if entry.ReportsTo != "" {
					line += " -> " + entry.ReportsTo
				}
				if entry.Budget != nil {
					line += fmt.Sprintf("  %d points", *entry.Budget)
				}
				fmt.Fprintln(w, line)
			}
			for _, scope := range sortedLabels(out.BudgetTotals) {
				fmt.Fprintf(w, "%s budget total: %d points\n", scope, out.BudgetTotals[scope])
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&filter, "scope", "", "show one scope (host, sprint:N, task:ID)")
	return cmd
}

func seatLine(entry Link) string {
	if entry.Holder == "" {
		return fmt.Sprintf("%s (%s)", entry.Label, entry.Liveness)
	}
	return fmt.Sprintf("%s: %s (%s)", entry.Label, entry.Holder, entry.Liveness)
}

func writeJSON(cmd *cobra.Command, value any) error {
	enc := json.NewEncoder(cmd.OutOrStdout())
	return enc.Encode(value)
}

type mutation struct {
	verb  string
	role  Role
	flags *pflag.FlagSet
	actor caller
}

func (m mutation) withFlag(name, value string) string {
	args := []string{"bashy", "team", m.verb, quote(m.role.Label)}
	m.flags.Visit(func(f *pflag.Flag) {
		if f.Name != name && f.Name != "json" {
			args = append(args, "--"+f.Name+"="+quote(f.Value.String()))
		}
	})
	if name != "" {
		args = append(args, "--"+name+"="+quote(value))
	}
	return strings.Join(args, " ")
}

func (m mutation) withParent(label string) string { return m.withFlag("reports-to", label) }

func (m mutation) stewardFix() string {
	return askSteward(m.withFlag("", ""))
}

func askSteward(command string) string {
	return "bashy mb send steward " + quote("Please run: "+command)
}

func newWriteCmd(verb string, jsonOut *bool) *cobra.Command {
	short := map[string]string{
		"add": "Create a role under an existing role", "set": "Edit a custom role",
		"rm": "Remove a role and reparent its children", "assign": "Seat a holder in a role", "vacate": "Unseat the current holder",
	}
	cmd := &cobra.Command{
		Use: verb + " ROLE", Short: short[verb], Args: argsExactly(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			actor, err := currentCaller(true)
			if err != nil {
				return err
			}
			path, err := storePath()
			if err != nil {
				return refuse("bashy inspect", "locate the Bashy home: %v", err)
			}
			change := mutation{verb: verb, role: Role{Label: normalizeLabel(args[0])}, flags: cmd.Flags(), actor: actor}
			entry, err := update(path, func(r *roster, g graph) (mutation, error) {
				return change.apply(r, g)
			})
			if err != nil {
				var denied *refusal
				if errors.As(err, &denied) {
					return err
				}
				return refuse("bashy ls -l "+quote(filepath.Dir(path)), "update the team store: %v", err)
			}
			if *jsonOut {
				return writeJSON(cmd, entry)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", verb, entry.Label)
			return nil
		},
	}
	flags := cmd.Flags()
	switch verb {
	case "add", "set":
		flags.String("reports-to", "", "parent role")
		flags.String("scope", "", "role scope (host, sprint:N, task:ID)")
		flags.String("decides", "", "comma-separated request kinds")
		flags.String("allow-risk", "", "comma-separated risk tags")
		flags.Int32("budget", 0, "budget in points")
		flags.String("expires", "", "end time in RFC3339 (empty clears)")
		if verb == "set" {
			flags.Bool("clear-budget", false, "remove the budget")
		}
	case "assign":
		flags.String("to", "", "agent or person to seat")
	}
	return cmd
}
