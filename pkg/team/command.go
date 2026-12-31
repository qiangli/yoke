package team

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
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
	channel  string
	instance string
	person   bool
}

// A terminal channel permits managing the reporting tree. Keep person
// false: neither an owner transfer nor an approval follows from authorship.
func teamWriter() (caller, error) {
	if s, ok := bus.CurrentSpeaker(); ok && s.Channel != "" {
		if s.Channel == "service" {
			return caller{}, refuse("ask the steward to manage the team", "services cannot manage team roles")
		}
		return caller{name: s.Name, channel: s.Channel}, nil
	}
	if principal.ResolveCaller().Agent == "unattributed" {
		return caller{}, refuse("reopen the assistant in your terminal or launch a registered member through the dispatcher", "no attached speaker for a team change")
	}
	return currentCaller(true)
}

func currentCaller(write bool) (caller, error) {
	// Who is calling comes from the ONE resolver ask uses too (Sprint 791),
	// for reads and writes alike, so the chain and the approvals queue never
	// disagree about a caller.
	who := principal.ResolveCaller()
	actor := caller{name: who.Agent, instance: who.Instance}
	if actor.instance == "" {
		actor.instance, _ = bus.ExplicitInstanceID(who.Agent)
	}
	if !who.IsAgent() {
		actor.person, actor.name = true, who.Person
	}
	if !write || actor.person {
		return actor, nil
	}
	as := who.Agent
	if actor.instance != "" {
		as = "instance/" + actor.instance
	}
	if as == "" {
		return caller{}, refuse("bashy agent whoami", "the caller has no agent identity")
	}
	name, err := bus.ResolveAuthoredActor(as)
	if err != nil {
		return caller{}, refuse("bashy agent whoami", "authenticate %q: %v", as, err)
	}
	// The authenticated author must be the one resolver's caller; identity
	// variables that disagree are refused, never resolved two ways (Sprint 791).
	if actor.instance == "" && !strings.EqualFold(name, who.Agent) {
		return caller{}, refuse("bashy agent whoami",
			"conflicting identity variables: this process resolves to %q but authenticates as %q; set one agent identity", who.Agent, name)
	}
	if who.Agent == "" {
		actor.name = name
	}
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
	cmd.AddCommand(newTakeCmd(&jsonOut), newChainCmd(&jsonOut), newShowCmd(&jsonOut), newApplyCmd(&jsonOut), newSaveCmd(&jsonOut), newTemplatesCmd(&jsonOut), newSetupCmd(&jsonOut))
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

func loadGraph(now time.Time) (graph, error) {
	path, err := storePath()
	if err != nil {
		return nil, refuse("bashy inspect", "locate the Bashy home: %v", err)
	}
	r, err := currentRoster(path, now)
	if err != nil {
		return nil, refuse("bashy ls -l "+quote(path), "read the team store: %v", err)
	}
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
			g, err := loadGraph(time.Now())
			if err != nil {
				return err
			}
			path, _, err := g.callerPath(from, RequestSprint(""), "bashy team chain")
			if err != nil {
				return err
			}
			if *jsonOut {
				return writeJSON(cmd, path)
			}
			for _, entry := range path {
				fmt.Fprintln(cmd.OutOrStdout(), seatLine(entry))
			}
			fmt.Fprintln(cmd.OutOrStdout(), BlockingQuestionLine)
			return nil
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "start at this role")
	return cmd
}

func newApplyCmd(jsonOut *bool) *cobra.Command {
	var scope string
	cmd := &cobra.Command{
		Use: "apply TEMPLATE", Short: "Apply a template's roles under a scope's conductor", Args: argsExactly(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if scope == "" {
				return refuse("bashy team apply "+normalizeLabel(args[0])+" --scope sprint:1", "apply requires --scope")
			}
			actor, err := teamWriter()
			if err != nil {
				return err
			}
			tmpl, _, err := loadTemplate(args[0])
			if err != nil {
				return err
			}
			created, err := ApplyTemplate(actor, tmpl, scope)
			if err != nil {
				return err
			}
			if *jsonOut {
				return writeJSON(cmd, created)
			}
			for _, r := range created {
				fmt.Fprintf(cmd.OutOrStdout(), "apply: %s -> %s [%s]\n", r.Label, r.ReportsTo, r.Scope)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&scope, "scope", "", "scope to apply to (sprint:N, host, task:ID)")
	return cmd
}

func newSaveCmd(jsonOut *bool) *cobra.Command {
	var scope string
	cmd := &cobra.Command{
		Use: "save TEMPLATE", Short: "Save the roles in a scope as a reusable template", Args: argsExactly(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if scope == "" {
				return refuse("bashy team save "+normalizeLabel(args[0])+" --scope sprint:1", "save requires --scope")
			}
			if _, err := teamWriter(); err != nil {
				return err
			}
			tmpl, err := SaveTemplate(args[0], scope)
			if err != nil {
				return err
			}
			if *jsonOut {
				return writeJSON(cmd, tmpl)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "save: %s (%d roles)\n", tmpl.Name, len(tmpl.Roles))
			return nil
		},
	}
	cmd.Flags().StringVar(&scope, "scope", "", "scope to save from (sprint:N, host, task:ID)")
	return cmd
}

func newTemplatesCmd(jsonOut *bool) *cobra.Command {
	return &cobra.Command{
		Use: "templates", Short: "List role templates (shipped and saved)", Args: argsExactly(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			list, err := ListTemplates()
			if err != nil {
				return err
			}
			if *jsonOut {
				return writeJSON(cmd, list)
			}
			for _, t := range list {
				var names []string
				for _, r := range t.Roles {
					names = append(names, r.Name)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s (%s): %s\n", t.Name, t.Source, strings.Join(names, ", "))
			}
			return nil
		},
	}
}

// loadTeamView hides completed seats only in Team. The board and routing
// still need the historical owner and successor for message forwarding.
func loadTeamView(now time.Time) (graph, error) {
	g, err := loadGraph(now)
	if err != nil {
		return nil, err
	}
	for label, l := range g {
		if l.ended {
			delete(g, label)
		}
	}
	return g, nil
}

func newShowCmd(jsonOut *bool) *cobra.Command {
	var filter string
	cmd := &cobra.Command{
		Use: "show", Short: "Show roles, point totals and members by scope", Args: argsExactly(0),
		RunE: func(cmd *cobra.Command, _ []string) error {
			now := time.Now()
			g, err := loadTeamView(now)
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
				Members      []Member         `json:"members"`
				Unavailable  string           `json:"members_unavailable,omitempty"`
			}{Roles: []Link{}, BudgetTotals: map[string]int64{}, Members: []Member{}}
			cards, _ := room.PeekMembers()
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
				out.Roles = append(out.Roles, displaySeat(entry, cards))
				if entry.Budget != nil {
					out.BudgetTotals[entry.Scope] += int64(*entry.Budget)
				}
			}
			rows, err := members(g)
			if err != nil {
				out.Unavailable = err.Error()
			}
			// The roles still help when the chain cannot be read.
			chain, _ := reporting(g, rows, now)
			for _, m := range rows {
				if m.inScope(scope, out.Roles) {
					m.Badge = MemberBadge(m, chain)
					out.Members = append(out.Members, m)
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
			estimate := false
			for _, m := range out.Members {
				fmt.Fprintln(w, m.Badge.Text()+"  "+m.line())
				estimate = estimate || m.Badge.How == badgeEstimate
			}
			if estimate {
				fmt.Fprintln(w, "~ estimate, not measured")
			}
			if out.Unavailable != "" {
				fmt.Fprintln(w, "members unavailable: "+out.Unavailable)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&filter, "scope", "", "show one scope (host, sprint:N, task:ID)")
	return cmd
}

func seatLine(entry Link) string {
	if entry.Interactive {
		return fmt.Sprintf("assistant: %s (interactive session, previous %s, expires %s)", entry.Holder, holderName(entry.Previous), entry.Expires.Format(time.RFC3339Nano))
	}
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
			actor, err := teamWriter()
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
		flags.String("decides", "", "comma-separated request kinds (decision, approval, action, info, triage, upgrade, install, build)")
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

// SeatSession resolves one live conversation. Never guess between
// instances of a family or fall back from a pinned instance to its name.
func SeatSession(holder, instance string, cards []room.Card) (room.Card, bool) {
	if holder == "" {
		return room.Card{}, false
	}
	// The instance claim and the terminal are usually separate cards.
	// Only a process with the recorded birth time can connect the two.
	var claim room.Card
	if instance != "" {
		for _, c := range cards {
			if c.ID != "instance:"+instance {
				continue
			}
			if claim.ID != "" || c.PID <= 0 || c.HolderStart == "" || (c.Instance != "" && c.Instance != instance) {
				return room.Card{}, false
			}
			claim = c
		}
		if claim.ID != "" {
			start, ok := room.PIDStart(claim.PID)
			if !ok || start != claim.HolderStart || !room.PidAlive(claim.PID) {
				return room.Card{}, false
			}
		}
	}
	var match room.Card
	for _, c := range cards {
		if c.CtlSock == "" && c.Mode != "weave" {
			continue
		}
		if claim.ID != "" {
			if c.CtlSock == "" || c.PID != claim.PID || c.HolderStart != claim.HolderStart || (c.Instance != "" && c.Instance != instance) {
				continue
			}
		} else if instance != "" {
			// Some launchers put the exact instance on the terminal itself.
			if c.Instance != instance || c.CtlSock == "" || c.PID <= 0 || c.HolderStart == "" {
				continue
			}
			if start, ok := room.PIDStart(c.PID); !ok || start != c.HolderStart || !room.PidAlive(c.PID) {
				continue
			}
		} else if c.ID != holder && c.Member != holder {
			continue
		}
		if match.ID != "" {
			return room.Card{}, false
		}
		match = c
	}
	return match, match.ID != ""
}

// Liveness here is presentation only. A running terminal does not renew a lease.
func displaySeat(l Link, cards []room.Card) Link {
	if l.Liveness == role.LivenessLapsed {
		if _, ok := SeatSession(l.Holder, l.instance, cards); ok {
			l.Liveness = role.LivenessLive
		}
	}
	return l
}
