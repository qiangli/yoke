package teamctl

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/foreman"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
)

// Seams for tests.
var (
	proveCaller = bus.ProveCaller
	holdsSeat   = func(label string) (bool, error) { return team.HoldsSeat(label, team.RequestScope{}, time.Now()) }
	ownerYes    = ask.OwnerYes

	openedByPerson = bus.OpenedByPerson
)

// order says on whose word the whole team is stopped or started.
type order struct{ by, words string }

func (o *order) flags(cmd *cobra.Command) {
	cmd.Flags().Bool("with-team", false, "include this agent’s team after owner confirmation")
	cmd.PreRunE = func(c *cobra.Command, args []string) error {
		if group, _ := c.Flags().GetBool("with-team"); group && (len(args) != 1 || args[0] == "now" || strings.HasPrefix(args[0], "+") || c.Flags().Changed("cancel") || c.Flags().Changed("ack")) {
			return errors.New("--with-team requires NAME and a single action")
		}
		return nil
	}

	cmd.Flags().StringVar(&o.words, "on-instruction", "", "the person's own words, recorded with the order; the person is still asked")
}

// allow checks the right to order: the person at their own terminal, or the
// steward, the assistant or an agent the person works with directly, and for
// these agents the owner's own yes. question is what the owner reads.
func (o *order) allow(cmd *cobra.Command, verb, question string) error {
	caller, err := proveCaller()
	if err == nil && caller.Person {
		o.by = "the owner at the terminal"
		return nil
	}
	who, ok := mayOrder(caller)
	if err != nil || !ok {
		return refuseOrder(verb)
	}
	needsYes, err := approvalNeeded()
	if err != nil {
		return err
	}
	if !needsYes {
		if strings.TrimSpace(o.words) == "" {
			return fmt.Errorf("the owner's words are missing\n  fix: bashy team %s --on-instruction \"<the owner's words>\"", verb)
		}
		o.by = "the owner through " + who
		return nil
	}
	if _, err := ownerYes(cmd.Context(), "team:"+verb, question, func(r ask.Request) {
		fmt.Fprintf(cmd.ErrOrStderr(), "waiting for the owner's yes in Needs you (request %s)\n", r.ID)
	}); err != nil {
		return fmt.Errorf("bashy team %s: %w", verb, err)
	}
	o.by = "the owner through " + who
	return nil
}

func refuseOrder(verb string) error {
	return fmt.Errorf(
		"only the owner, the steward, the assistant or an agent the owner works with directly may run bashy team %s\n"+
			"  fix: run it in a terminal window of your own session, or use the Team page (bashy app); an agent can ask its manager or the steward: bashy steward ping --body \"please order bashy team %s: WHY\"",
		verb, verb,
	)
}

// mayOrder names the caller's standing. A worker or a manager has none, not
// even with a question to the owner.
func mayOrder(caller bus.ProvenCaller) (string, bool) {
	for _, seat := range []string{"assistant", "steward"} {
		if held, err := holdsSeat(seat); err == nil && held {
			return "the " + seat, true
		}
	}
	if caller.Session == "" {
		// A vendor window the person opened without bashy. A remote channel has
		// a tool but no name.
		return caller.Tool, caller.Tool != "" && len(caller.Names) > 0
	}
	c, err := cardOf(caller.Session)
	// An empty LaunchedBy proves nothing: the launcher may have been unknown.
	return c.ID, err == nil && c.Mode == "interactive" && c.LaunchedBy == "" && openedByPerson(c)
}

// approvalNeeded is true unless the owner turned the question off for this
// computer: {"order_approval": false} in team/settings.json.
func approvalNeeded() (bool, error) {
	path, err := teamrun.Path()
	if err != nil {
		return true, err
	}
	path = filepath.Join(filepath.Dir(path), "settings.json")
	cfg := struct {
		Ask *bool `json:"order_approval"`
	}{}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &cfg)
	}
	if err != nil {
		return true, fmt.Errorf("read %s: %w", path, err)
	}
	return cfg.Ask == nil || *cfg.Ask, nil
}

// Commands are added to `bashy team`.
func Commands() []*cobra.Command {
	return []*cobra.Command{stopCmd(false), stopCmd(true), startCmd(), pauseCmd(), resumeCmd(), statusCmd(), readyCmd(), memberCmd(), healCmd()}
}

func healCmd() *cobra.Command {
	var o order
	var session string
	cmd := &cobra.Command{
		Use:       "heal [on|off]",
		Short:     "Show or set automatic waking and free-agent reporting for live sessions",
		Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
		ValidArgs: []string{"on", "off"},
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			session = strings.TrimSpace(session)
			if len(args) == 1 {
				on := args[0] == "on"
				target := "all live sessions"
				if session != "" {
					target = session
				}
				if err := o.allow(cmd, "heal", fmt.Sprintf("Turn team auto-heal %s for %s?", args[0], target)); err != nil {
					return err
				}
				var err error
				if session != "" {
					_, err = teamrun.SetHealSetting(nil, session, &on)
				} else {
					_, err = teamrun.SetHealSetting(&on, "", nil)
				}
				if err != nil {
					return err
				}
			}
			cfg, err := teamrun.ReadHealSettings()
			if err != nil {
				return err
			}
			if asJSON(cmd) {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(cfg)
			}
			word := "off"
			if cfg.On {
				word = "on"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "auto-heal: %s\n", word)
			for k, v := range cfg.Sessions {
				sw := "off"
				if v {
					sw = "on"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "  %s: %s\n", k, sw)
			}
			return nil
		},
	}
	o.flags(cmd)
	cmd.Flags().StringVar(&session, "session", "", "set the switch for one session or member name")
	return cmd
}

func stopCmd(restart bool) *cobra.Command {
	var o order
	var limit, longest time.Duration
	var now, cancel, halt bool
	verb := "stop"
	cmd := &cobra.Command{
		Use: "stop [NAME | now | +MINUTES]", Short: "Stop one named agent or all agents on this computer",
		Long: `With NAME, ask only that agent to save a note and stop. Independent workers
finish their current work. The name now and +MINUTES are reserved for a
computer-wide stop. Use --now with NAME to stop its idle sessions immediately.

Without NAME, end all agents on this computer. The computer, its services and this session stay.

Every agent is asked to save its work and leave a note, then ended: workers,
managers, steward, assistant. One that answers "ready" is ended at once; one
that answers with more work to do gets more time, up to --max. One that does
not answer by --time is killed. No agent can start until: bashy team start`,
		Args: cobra.MaximumNArgs(1), SilenceUsage: true,
	}
	if restart {
		verb = "restart"
		cmd.Use, cmd.Short, cmd.Long = "restart [NAME | now | +MINUTES]", "Stop one named agent or all agents and bring them back", ""
	}
	o.flags(cmd)
	cmd.Flags().DurationVar(&limit, "time", teamrun.DefaultLimit, "how long an agent may take to answer")
	cmd.Flags().DurationVar(&longest, "max", teamrun.DefaultMax, "the most an agent that answers can get")
	cmd.Flags().BoolVar(&now, "now", false, "end idle agents at once; busy ones get 3 minutes to wrap up")
	if !restart {
		cmd.Flags().BoolVarP(&cancel, "cancel", "c", false, "call off a stop that is counting down")
		cmd.Flags().BoolVarP(&halt, "halt", "H", true, "stay stopped until bashy team start (this is what stop does)")
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 1 {
			if args[0] != "now" && !strings.HasPrefix(args[0], "+") {
				if cancel && !now {
					return cancelNamed(cmd, args[0])
				}
				if cancel || !halt && !restart || limit <= 0 || longest <= 0 {
					return fmt.Errorf("choose one action: bashy team stop %s or bashy team stop %s --cancel", args[0], args[0])
				}
				return namedCmd(cmd, args[0], teamrun.Options{Limit: limit, Max: longest, Now: now}, false)
			}
			if args[0] == "now" {
				now = true
			} else if d, err := time.ParseDuration(strings.TrimPrefix(args[0], "+") + "m"); strings.HasPrefix(args[0], "+") && err == nil && d > 0 {
				limit = d
			} else {
				return fmt.Errorf("%q is no time\n  fix: bashy team %s now   or: bashy team %s +10", args[0], verb, verb)
			}
		}
		if limit <= 0 || longest <= 0 {
			return fmt.Errorf("--time and --max must be longer than zero\n  fix: bashy team %s --now", verb)
		}
		question := "Stop all agents on this computer?"
		switch {
		case cancel:
			question = "Cancel the stop that is counting down?"
		case restart:
			question = "Restart all agents on this computer?"
		}
		if now {
			question += " Now: busy agents get 3 minutes."
		} else if !cancel {
			question += fmt.Sprintf(" They get %s to save their work, %s at most.", limit, max(limit, longest))
		}
		if err := o.allow(cmd, verb, question); err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		if cancel {
			st, err := teamrun.Cancel(time.Now())
			if err != nil {
				return err
			}
			tellAll(st.Agents, "The stop is cancelled. Go on with your work.")
			return show(cmd, st)
		}
		self, _ := proveCaller()
		quiet := asJSON(cmd)
		st, err := teamrun.Stop(cmd.Context(), live{self}, func() ([]teamrun.Agent, error) { return sessions(self, time.Now()) }, teamrun.Options{
			By: o.by, Words: o.words, Kept: self.Session, Limit: limit, Max: longest, Now: now,
			Say: func(line string) {
				if !quiet {
					fmt.Fprintln(out, line)
				}
			},
		})
		if err != nil {
			return err
		}
		if restart {
			return finishRestart(cmd, st, start)
		}
		if err := retireStoppedMailboxes(st); err != nil {
			return fmt.Errorf("team stopped but could not retire a mailbox: %w", err)
		}
		return show(cmd, st)
	}
	return cmd
}

func startCmd() *cobra.Command {
	var o order
	var fromNote bool
	cmd := &cobra.Command{Use: "start [NAME]", Short: "Start one named agent or reopen the computer and restore the team", Args: cobra.MaximumNArgs(1), SilenceUsage: true}
	o.flags(cmd)
	cmd.Flags().BoolVar(&fromNote, "steward-from-note", false, "start the steward from its note in a new conversation")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 1 {
			return namedCmd(cmd, args[0], teamrun.Options{}, fromNote)
		}
		question := "Start the agents of this computer again?"
		if fromNote {
			question += " Start the steward in a new conversation from its note."
		}
		if err := o.allow(cmd, "start", question); err != nil {
			return err
		}
		return start(cmd)
	}
	return cmd
}

func start(cmd *cobra.Command) error {
	if err := teamrun.SetAside(); err != nil {
		return err
	}
	if _, err := teamrun.Open(); err != nil {
		return err
	}
	return restore(cmd)
}

// missing lists who would come back now: ended by the last stop or cut off.
func missing() ([]teamrun.Agent, error) {
	st, err := teamrun.Load()
	if err != nil {
		return nil, err
	}
	lost, err := teamrun.Lost(time.Now())
	if err != nil {
		return nil, err
	}
	roles := team.HostRoles(time.Now())
	for i := range lost {
		lost[i].Rank = teamrun.Manager
		if lost[i].Kind == "foreman" { // its card names the foreman session, which knows the task
			if f, err := foreman.NewStore("", lost[i].Task).LoadState(); err == nil {
				lost[i].Task, lost[i].Limit = f.Goal, f.MaxRuntime
			}
		}
		if held := roles(lost[i].ID, lost[i].Name); slices.Contains(held, "assistant") {
			lost[i].Rank = teamrun.Assistant
		} else if lost[i].Kind == "steward" {
			lost[i].Rank = teamrun.Steward
		}
	}
	running, err := sessions(bus.ProvenCaller{}, time.Now())
	if err != nil {
		return nil, err
	}
	return st.Restore(lost, running), nil
}

// restore brings the missing agents back, each one once.
func restore(cmd *cobra.Command) error {
	release, err := teamrun.Restoring()
	if err != nil {
		return err
	}
	defer release()
	agents, err := missing()
	if err != nil {
		return err
	}
	before, err := teamrun.Load()
	if err != nil {
		return err
	}
	var failed error
	for _, a := range agents {
		if before.Held(a.Name) {
			if !asJSON(cmd) {
				fmt.Fprintf(cmd.OutOrStdout(), "%s stays paused\n", a.Name)
			}
			continue
		}
		launch := a
		if f := cmd.Flags().Lookup("steward-from-note"); f != nil && f.Value.String() == "true" && a.Kind == "steward" {
			launch.Conversation = ""
		}
		how, err := bringBack(launch)
		var left leftToOwner
		if errors.As(err, &left) {
			a.Why = string(left)
		} else if err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s: %w", a.Name, err))
			how = ""
		} else {
			teamrun.Forget(a)
		}
		if err := teamrun.CameBack(a, how); err != nil {
			return err
		}
		if how != "" && !asJSON(cmd) {
			fmt.Fprintf(cmd.OutOrStdout(), "%s (%s): %s\n", a.Name, teamrun.RankName(a.Rank), how)
		}
	}
	st, err := teamrun.Load()
	if err != nil {
		return err
	}
	if err := show(cmd, st); err != nil {
		return err
	}
	if failed != nil {
		return fmt.Errorf("not all agents came back:\n%w\n  fix: try those again with: bashy team start", failed)
	}
	return nil
}

func pauseCmd() *cobra.Command {
	var o order
	cmd := &cobra.Command{Use: "pause [NAME]", Short: "Agents stop at a safe point and nothing new starts; their sessions stay open", Args: cobra.MaximumNArgs(1), SilenceUsage: true}
	o.flags(cmd)
	cmd.Flags().String("ack", "", "acknowledge the current session’s pause request")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if cmd.Flags().Changed("ack") {
			if len(args) > 0 {
				return errors.New("acknowledge only your own pause")
			}
			caller, err := proveCaller()
			if err != nil {
				return err
			}
			token, _ := cmd.Flags().GetString("ack")
			return teamrun.Acknowledge(caller.Session, caller.Start, token)
		}
		if len(args) == 1 {
			return namedCmd(cmd, args[0], teamrun.Options{}, false)
		}
		if err := o.allow(cmd, "pause", "Pause all agents on this computer?"); err != nil {
			return err
		}
		self, _ := proveCaller()
		agents, err := sessions(self, time.Now())
		if err != nil {
			return err
		}
		if err := teamrun.Pause(o.by, o.words, time.Now()); err != nil {
			return err
		}
		report(cmd, agents, tellAll(agents, "PAUSE of all agents on this computer, ordered by "+o.by+". Stop at the next safe point, save your work and wait. Start nothing new. You will be told to go on."), "asked to pause")
		return nil
	}
	return cmd
}

func resumeCmd() *cobra.Command {
	var o order
	cmd := &cobra.Command{Use: "resume [NAME]", Short: "Go on after bashy team pause", Args: cobra.MaximumNArgs(1), SilenceUsage: true}
	o.flags(cmd)
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if len(args) == 1 {
			return namedCmd(cmd, args[0], teamrun.Options{}, false)
		}
		if err := o.allow(cmd, "resume", "Let the paused agents go on?"); err != nil {
			return err
		}
		if err := teamrun.Resume(); err != nil {
			return err
		}
		self, _ := proveCaller()
		agents, err := sessions(self, time.Now())
		if err != nil {
			return err
		}
		st, e := teamrun.Load()
		if e != nil {
			return e
		}
		agents = slices.DeleteFunc(agents, func(a teamrun.Agent) bool { return st.Held(a.ID) })
		report(cmd, agents, tellEach(agents, func(a teamrun.Agent) string {
			return resumeBrief(a, "The pause is over. Check the state (git status, bashy inbox) and go on with your work.")
		}), "told to go on")
		return restore(cmd)
	}
	return cmd
}

// tellAll reaches all at once: one session can take a minute to take a line.
func tellAll(agents []teamrun.Agent, text string) map[string]error {
	return tellEach(agents, func(teamrun.Agent) string { return text })
}

func tellEach(agents []teamrun.Agent, message func(teamrun.Agent) string) map[string]error {
	type result struct {
		id  string
		err error
	}
	results := make(chan result)
	n := 0
	for _, a := range agents {
		if a.Done() {
			continue
		}
		n++
		go func() { results <- result{a.ID, live{}.Ask(a, message(a))} }()
	}
	out := map[string]error{}
	for range n {
		r := <-results
		out[r.id] = r.err
	}
	return out
}

func report(cmd *cobra.Command, agents []teamrun.Agent, errs map[string]error, done string) {
	for _, a := range agents {
		line := done
		if err := errs[a.ID]; err != nil {
			line = "not reached: " + err.Error()
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s (%s): %s\n", a.Name, teamrun.RankName(a.Rank), line)
	}
}

func statusCmd() *cobra.Command {
	return &cobra.Command{Use: "status [NAME]", Short: "Show one agent’s sessions or the state of the whole team", Args: cobra.MaximumNArgs(1), SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				return namedCmd(cmd, args[0], teamrun.Options{}, false)
			}
			st, err := teamrun.Load()
			if err != nil {
				return err
			}
			if err := show(cmd, st); err != nil || asJSON(cmd) {
				return err
			}
			back, err := missing()
			if err != nil {
				return err
			}
			for _, a := range back {
				fmt.Fprintf(cmd.OutOrStdout(), "  would come back with bashy team start: %s (%s)\n", a.Name, a.State)
			}
			return nil
		}}
}

func readyCmd() *cobra.Command {
	var note string
	var more time.Duration
	cmd := &cobra.Command{Use: "ready", Short: "An agent's answer to a stop: wrapped up, or needs more time", Args: cobra.NoArgs, SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(note) == "" {
				return errors.New("ready needs a note for whoever goes on\n  fix: bashy team ready --note 'what is done, commits, what is half done, next step'")
			}
			caller, err := proveCaller()
			if err != nil {
				return fmt.Errorf("cannot tell which session answers: %w", err)
			}
			a, err := teamrun.Answer(append([]string{caller.Session}, caller.Names...), note, teamrun.Conversation(caller.Tool, os.Getenv), more, time.Now())
			if err != nil {
				return err
			}
			if more > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "noted; you have until %s\n", a.Until.Local().Format("15:04:05"))
				return nil
			}
			fmt.Fprintln(cmd.OutOrStdout(), "noted; do nothing more, bashy ends this session")
			return nil
		}}
	cmd.Flags().StringVar(&note, "note", "", "state, commits, what is half done, next step; with --more: why")
	cmd.Flags().DurationVar(&more, "more", 0, "ask for this much more time, such as 5m")
	return cmd
}

func asJSON(cmd *cobra.Command) bool {
	on, _ := cmd.Flags().GetBool("json")
	return on
}

func show(cmd *cobra.Command, st teamrun.State) error {
	out := cmd.OutOrStdout()
	if asJSON(cmd) {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	}
	write(out, st)
	return nil
}

func write(out io.Writer, st teamrun.State) {
	line := "agents: " + st.State
	if st.By != "" {
		line += ", last ordered by " + st.By + " at " + st.Began.Local().Format("2006-01-02 15:04")
	}
	fmt.Fprintln(out, line)
	if st.Kept != "" {
		fmt.Fprintf(out, "  %s gave the order and stays\n", st.Kept)
	}
	if st.LastHeal != nil {
		fmt.Fprintf(out, "  last heal: %s %s %s (%s)\n", st.LastHeal.At.UTC().Format(time.RFC3339), st.LastHeal.Session, st.LastHeal.Action, room.Brief(st.LastHeal.Reason, 160))
	}
	agents := slices.Clone(st.Agents)
	slices.SortStableFunc(agents, func(a, b teamrun.Agent) int { return b.Rank - a.Rank })
	for _, a := range agents {
		if st.State == teamrun.Running && !a.Done() {
			continue // it was asked and then the stop was called off
		}
		if a.Back != "" {
			fmt.Fprintf(out, "  %-24s %-9s back    %s\n", a.Name, teamrun.RankName(a.Rank), room.Brief(a.Back, 160))
			continue
		}
		fmt.Fprintf(out, "  %-24s %-9s %-7s", a.Name, teamrun.RankName(a.Rank), a.State)
		if a.Why != "" {
			fmt.Fprintf(out, " %s;", room.Brief(a.Why, 160))
		}
		if a.Done() && a.Conversation == "" && !a.Empty {
			fmt.Fprint(out, " no conversation kept, a start uses the note;")
		}
		fmt.Fprintln(out)
	}
	switch st.State {
	case teamrun.Stopped:
		fmt.Fprintln(out, "bring them back: bashy team start")
	case teamrun.Stopping:
		fmt.Fprintln(out, "call it off: bashy team stop -c")
	case teamrun.Paused:
		fmt.Fprintln(out, "go on: bashy team resume")
	}
}

// A mailbox archive failure cannot strand the whole team after a stop.
func finishRestart(cmd *cobra.Command, st teamrun.State, begin func(*cobra.Command) error) error {
	cleanup := retireStoppedMailboxes(st)
	if cleanup != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), "A stopped window's mailbox could not be archived. Restarting the agents anyway.")
	}
	err := begin(cmd)
	if cleanup != nil {
		return errors.Join(err, fmt.Errorf("mailbox cleanup failed: %w", cleanup))
	}
	return err
}
