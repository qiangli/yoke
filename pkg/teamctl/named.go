package teamctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/foreman"
	"github.com/qiangli/yoke/pkg/resources"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
	"github.com/qiangli/yoke/pkg/weave"
	"github.com/spf13/cobra"
)

type Window struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	State    string `json:"state"`
	Activity string `json:"activity"`
	Task     string `json:"task,omitempty"`
}
type Result struct {
	Name     string            `json:"name"`
	Windows  []Window          `json:"windows"`
	Messages []string          `json:"messages,omitempty"`
	LastHeal *teamrun.HealStep `json:"last_heal,omitempty"`
}
type inventory struct {
	live, saved []teamrun.Agent
	members     []team.Member
}

func inventoryNow() (inventory, error) {
	var inv inventory
	var err error
	inv.members, err = team.PeekMembers()
	if err != nil {
		return inv, err
	}
	inv.live, err = sessions(bus.ProvenCaller{}, time.Now())
	if err != nil {
		return inv, err
	}
	for i := range inv.live {
		a := &inv.live[i]
		if c, ok := room.PeekMember(a.ID); ok && sessionOf(c) == a.Session {
			if c.Member != "" {
				a.Name = c.Member
			}
			if a.Kind == "weave" && c.Principal != "" {
				if id, ok := bus.ExplicitInstanceID(c.Principal); ok {
					if inst, e := bus.InstanceStoreFn().Get(id); e == nil {
						a.Name = inst.Family
					}
				} else {
					a.Name = c.Principal
				}
			}
		}
		for _, m := range inv.members {
			if m.Session == a.ID && m.Name != "" {
				a.Name = m.Name
			}
		}
	}
	for i := range inv.live {
		a := &inv.live[i]
		if a.Rank == teamrun.Worker {
			continue
		}
		for _, m := range inv.members {
			if m.Starter != a.Name && m.Starter != a.ID || !m.Working() || m.Session == "" || m.Name == a.Name {
				continue
			}
			w := teamrun.WorkerRef{Sprint: m.Sprint, Name: m.Name, ID: m.Session, Task: m.Task}
			if c, ok := room.PeekMember(m.Session); ok {
				w.Session = sessionOf(c)
			}
			for _, worker := range inv.live {
				if worker.ID == w.ID {
					w.Foreman = worker.Foreman
				}
			}
			a.Workers = append(a.Workers, w)
		}
	}
	st, err := teamrun.Load()
	if err != nil {
		return inv, err
	}
	lost, err := teamrun.PeekLost(time.Now())
	if err != nil {
		return inv, err
	}
	if st.Named != nil {
		inv.saved = st.Named.Back()
	}
	for _, a := range st.Restore(lost, inv.live) {
		if !slices.ContainsFunc(inv.saved, func(b teamrun.Agent) bool { return a.ID == b.ID && a.Name == b.Name }) {
			inv.saved = append(inv.saved, a)
		}
	}
	return inv, nil
}

func (v inventory) selectName(raw string) (inventory, string, error) {
	name := ""
	match := func(key, alias string) error {
		if key != "" && (strings.EqualFold(raw, key) || strings.EqualFold(raw, alias)) {
			if name != "" && name != key {
				return fmt.Errorf("ambiguous agent %q: try bashy team status %s or bashy team status %s", raw, name, key)
			}
			name = key
		}
		return nil
	}
	if raw == "" || strings.TrimSpace(raw) != raw || strings.HasPrefix(raw, "+") || strings.HasPrefix(raw, "-") {
		return inventory{}, "", errors.New("supply one agent name")
	}
	for _, m := range v.members {
		if err := match(m.Name, m.Nick); err != nil {
			return inventory{}, "", err
		}
	}
	for _, group := range [][]teamrun.Agent{v.live, v.saved} {
		for _, a := range group {
			if err := match(a.Name, a.ID); err != nil {
				return inventory{}, "", err
			}
		}
	}
	if name == "" {
		return inventory{}, "", fmt.Errorf("unknown agent %q", raw)
	}
	var result inventory
	for _, a := range v.live {
		if a.Name == name {
			result.live = append(result.live, a)
		}
	}
	for _, a := range v.saved {
		if a.Name == name {
			result.saved = append(result.saved, a)
		}
	}
	for _, m := range v.members {
		if m.Name == name {
			result.members = append(result.members, m)
		}
	}
	return result, name, nil
}
func (v inventory) status(name string) Result {
	r := Result{Name: name, Windows: []Window{}}
	st, _ := teamrun.Load()
	for _, a := range v.live {
		if p, ok := st.PauseFor(a); ok {
			label := "pause requested"
			if p.Ready {
				label = "paused"
			}
			r.Messages = append(r.Messages, a.ID+" "+label)
		}
		activity := "unknown"
		for _, m := range v.members {
			if m.Session != a.ID {
				continue
			}
			switch m.Activity {
			case "working":
				activity = "running"
			case "quiet", "idle":
				activity = "idle"
			case "free":
				activity = "free"
			case "waiting_owner", "waiting_member", "requires_action":
				activity = "requires_action"
			}
		}
		if a.Empty {
			activity = "unknown"
		}
		r.Windows = append(r.Windows, Window{a.ID, a.Kind, "open", activity, a.Task})
		for _, w := range a.Workers {
			r.Windows = append(r.Windows, Window{w.ID, "worker", "open", "running", w.Task})
		}
	}
	for _, a := range v.saved {
		r.Windows = append(r.Windows, Window{a.ID, a.Kind, "saved", "unknown", a.Task})
	}
	if states, err := teamrun.LoadHealSessions(); err == nil {
		for _, hs := range states {
			if (strings.EqualFold(hs.Member, name) || strings.EqualFold(hs.Session, name)) && hs.LastStep != nil {
				if r.LastHeal == nil || hs.LastStep.At.After(r.LastHeal.At) {
					cp := *hs.LastStep
					r.LastHeal = &cp
				}
			}
		}
	}
	return r
}

var errNeedsOwner = errors.New("this action requires the owner’s approval")

func authorized(caller bus.ProvenCaller, a teamrun.Agent, open bool) error {
	if caller.Person {
		return nil
	}
	denied := errNeedsOwner
	if caller.Session == "" || caller.Start == "" {
		return denied
	}
	target := []string{a.Name}
	if open {
		c, err := card(a)
		if err != nil {
			return err
		}
		if c.ID == caller.Session && c.HolderStart == caller.Start {
			return nil
		}
		if c.LaunchedBy == caller.Session && c.LaunchStart == caller.Start && a.Rank == teamrun.Worker {
			return nil
		}
		target = append(target, bus.CardNames(c)...)
	}
	ok, err := team.Above(append([]string{caller.Session}, caller.Names...), target, time.Now())
	if err != nil {
		return err
	}
	if !ok {
		return denied
	}
	return nil
}

type scopedOps struct {
	live
	ctx context.Context
}

func weaveOrder(ctx context.Context, id, action string) error {
	return weave.ControlSession(ctx, id, action, func(ctx context.Context, pid int) (string, error) {
		p, err := resources.LookupProcessIdentity(ctx, pid)
		return p.StartID, err
	})
}
func (o scopedOps) Exit(a teamrun.Agent) (string, error) {
	if a.Kind != "weave" {
		return o.live.Exit(a)
	}
	if _, err := card(a); err != nil {
		return "", err
	}
	if err := weaveOrder(o.ctx, a.ID, "pause"); err != nil {
		return "", err
	}
	for until := time.Now().Add(exitWait); o.Alive(a) && time.Now().Before(until); {
		time.Sleep(100 * time.Millisecond)
	}
	return "", nil
}
func (o scopedOps) Kill(a teamrun.Agent) error {
	if a.Kind == "weave" {
		return errors.New("weave did not checkpoint safely")
	}
	return o.live.Kill(a)
}

var inspectNamed = inventoryNow
var launchNamed = func(ctx context.Context, a teamrun.Agent) (string, error) {
	if a.Kind == "weave" {
		return "requested resume of the saved weave job", weaveOrder(ctx, a.ID, "resume")
	}
	return restoreLaunch(a, "bashy team start "+a.Name+" --steward-from-note")
}

func runNamed(ctx context.Context, caller bus.ProvenCaller, verb, raw string, opts teamrun.Options, fromNote bool) (Result, error) {
	var r Result
	if verb != "status" {
		if verb != "start" && verb != "restart" && verb != "stop" && verb != "pause" && verb != "resume" {
			return r, errors.New("unknown action")
		}
		release, err := teamrun.Restoring()
		if err != nil {
			return r, err
		}
		defer release()
	}
	return runLocked(ctx, caller, verb, raw, opts, fromNote)
}
func runLocked(ctx context.Context, caller bus.ProvenCaller, verb, raw string, opts teamrun.Options, fromNote bool) (Result, error) {
	var r Result
	if verb != "status" {
		if err := teamrun.MayStart(); err != nil {
			return r, err
		}
	}
	all, err := inspectNamed()
	if err != nil {
		return r, err
	}
	selected, name, err := all.selectName(raw)
	if err != nil {
		return r, err
	}
	return runSelected(ctx, caller, verb, name, opts, fromNote, all, selected)
}

// StartSavedForBrief uses the named start path under the same lock. Only
// absence of a saved session allows the console to start a fresh pool chat.
func StartSavedForBrief(ctx context.Context, holder string) (bool, error) {
	release, err := teamrun.Restoring()
	if err != nil {
		return false, err
	}
	defer release()
	if err := teamrun.MayStart(); err != nil {
		return false, err
	}
	all, err := inspectNamed()
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(all.saved, func(a teamrun.Agent) bool { return strings.EqualFold(a.Name, holder) }) {
		return false, nil
	}
	selected, name, err := all.selectName(holder)
	if err != nil {
		return false, err
	}
	if len(selected.saved) != 1 || selected.saved[0].Kind == "weave" {
		return false, errors.New("choose a saved conversation on Team")
	}
	_, err = runSelected(ctx, bus.ProvenCaller{Person: true}, "start", name, teamrun.Options{}, false, all, selected)
	return err == nil, err
}

func runSelected(ctx context.Context, caller bus.ProvenCaller, verb, name string, opts teamrun.Options, fromNote bool, all, selected inventory) (Result, error) {
	var r Result
	var err error
	if opts.GroupID != "" {
		if verb == "stop" {
			for i := range selected.live {
				selected.live[i].GroupID = opts.GroupID
			}
		}
		if verb == "start" || verb == "resume" {
			selected.saved = slices.DeleteFunc(selected.saved, func(a teamrun.Agent) bool { return a.GroupID != opts.GroupID })
			if len(selected.saved) == 0 && (verb == "start" || len(selected.live) == 0) {
				return Result{Name: name, Messages: []string{"No matching saved session."}}, nil
			}
		}
	}
	r = selected.status(name)
	if verb == "status" {
		if len(selected.live) == 0 {
			st, e := teamrun.Load()
			if e != nil {
				return r, e
			}
			if st.Held(name) {
				r.Messages = append(r.Messages, name+" stays paused")
			}
		}
		return r, nil
	}
	if verb == "resume" && len(selected.live) == 0 && len(selected.saved) > 0 {
		verb = "start"
	}
	if verb == "pause" || verb == "resume" {
		return changePause(caller, verb, selected, r, opts.GroupID)
	}
	if verb == "stop" || verb == "restart" {
		for _, a := range selected.live {
			if caller.Session != "" && caller.Session == a.ID {
				return r, fmt.Errorf("this session cannot finish its own countdown. Ask your supervisor or the personal assistant to run: bashy team %s %s", verb, name)
			}
		}
	}
	if verb == "restart" {
		// A restart may restore only the launches whose stop was authorized.
		// Earlier saved windows can belong to a different supervisor.
		if len(selected.saved) > 0 {
			return r, fmt.Errorf("this agent also has saved sessions. Run bashy team stop %s and check bashy team status %s before starting", name, name)
		}
	}
	if verb != "start" {
		if slices.ContainsFunc(selected.members, func(m team.Member) bool { return m.State == "leased" && m.Bench }) {
			if verb != "stop" {
				return r, errors.New("finish the current assignment before starting new work")
			}
			for _, a := range selected.live {
				if !slices.ContainsFunc(selected.members, func(m team.Member) bool { return m.State == "leased" && m.Session == a.ID }) {
					return r, errors.New("this agent has a separate session and a leased assignment; end the assignment first")
				}
			}
			for _, m := range selected.members {
				if m.State != "leased" || agentpool.HoldsLease(m.Session, caller.Session, caller.Start) {
					continue
				}
				if e := authorized(caller, teamrun.Agent{Name: name}, false); e != nil {
					return r, e
				}
			}
			pool, e := resources.OpenAgentPool(ctx)
			if e != nil {
				return r, e
			}
			_, e = pool.StopMember(ctx, name)
			if e == nil {
				r.Messages = append(r.Messages, name+" stopped")
			}
			return r, e
		}
		if len(selected.live) == 0 {
			return r, fmt.Errorf("no open session to stop. Check bashy team status %s", name)
		}
		for i, a := range selected.live {
			if err := authorized(caller, a, true); err != nil {
				return r, err
			}
			if a.Kind == "weave" {
				selected.live[i].Checkpoint = true
			}
			if verb == "restart" && cannotRestart(a) {
				return r, fmt.Errorf("this launch requires a manual start. Inspect bashy team status %s before running bashy team stop %s", name, name)
			}
		}
		opts.Named = true
		opts.Target = name
		opts.By = caller.String()
		opts.Say = func(s string) { r.Messages = append(r.Messages, s) }
		st, e := teamrun.Stop(ctx, scopedOps{live{caller}, ctx}, func() ([]teamrun.Agent, error) { return selected.live, nil }, opts)
		if e != nil {
			return r, e
		}
		var stopped teamrun.State
		for _, a := range st.Agents {
			if a.Name != name {
				continue
			}
			if a.State == teamrun.Failed {
				return r, fmt.Errorf("could not stop %s: %s", a.ID, a.Why)
			}
			if strings.HasPrefix(a.Note, "(written by bashy") {
				r.Messages = append(r.Messages, a.ID+" left no note")
			}
			stopped.Agents = append(stopped.Agents, a)
		}
		_, cleanupErr := teamrun.Update(func(s *teamrun.State) error {
			for _, a := range stopped.Agents {
				if _, ok := s.PauseFor(a); ok {
					delete(s.Pauses, a.ID)
				}
			}
			return nil
		})
		err = errors.Join(cleanupErr, retireStoppedMailboxes(stopped))
		if verb == "stop" {
			return r, err
		}
		all, e = inspectNamed()
		if e != nil {
			return r, errors.Join(err, e)
		}
		selected, _, e = all.selectName(name)
		if e != nil {
			return r, errors.Join(err, e)
		}
	}
	if len(selected.live) > 0 || slices.ContainsFunc(selected.members, func(m team.Member) bool { return m.Working() }) {
		return r, errors.Join(err, errors.New("already running, no second copy started"))
	}
	if len(selected.saved) == 0 {
		if verb == "restart" {
			return r, errors.New("no saved session to restart")
		}
		if !slices.ContainsFunc(selected.members, func(m team.Member) bool { return m.Bench && !m.Working() && !m.Turn.Active(time.Now()) }) {
			return r, errors.New("no saved session or available member")
		}
		selected.saved = []teamrun.Agent{{Name: name, Kind: "foreman", Rank: teamrun.Manager, Task: "wait for an assignment"}}
	}
	if fromNote && !slices.ContainsFunc(selected.saved, func(a teamrun.Agent) bool { return a.Kind == "steward" }) {
		return r, errors.New("no saved steward for that name")
	}
	for _, a := range selected.saved {
		if verb == "start" {
			if e := authorized(caller, a, false); e != nil {
				return r, e
			}
		}
	}
	// All saved launches have passed authorization. Only an explicit
	// named return can withdraw a hold left by an ended session.
	held, e := teamrun.Load()
	if e != nil {
		return r, e
	}
	if held.Held(name) {
		_, e = teamrun.Update(func(s *teamrun.State) error {
			if s.State != teamrun.Running {
				return teamrun.ErrCancelled
			}
			for id, p := range s.Pauses {
				if p.Name == name && (opts.GroupID == "" || p.GroupID == opts.GroupID) {
					delete(s.Pauses, id)
				}
			}
			return nil
		})
		if e != nil {
			return r, e
		}
	}
	for _, a := range selected.saved {
		if e := teamrun.MayStart(); e != nil {
			return r, errors.Join(err, e)
		}
		launch := a
		for _, w := range a.Workers {
			line := workerReport(w, all)
			r.Messages = append(r.Messages, line)
			launch.Note += "\n" + line
		}
		if fromNote && launch.Kind == "steward" {
			launch.Conversation = ""
		}
		how, e := launchNamed(ctx, launch)
		if e != nil {
			if held.Held(name) {
				r.Messages = append(r.Messages, name+" remains stopped")
			}
			return r, errors.Join(err, e)
		}
		r.Messages = append(r.Messages, a.Name+" "+how)
		if a.ID != "" {
			if e := teamrun.NamedReturn(a, how); e != nil {
				return r, errors.Join(err, e)
			}
			teamrun.Forget(a)
		}
	}
	return r, err
}

// OwnerAction is for the console after its local owner and origin checks.
func OwnerAction(ctx context.Context, verb, name string) (Result, error) {
	return runNamed(ctx, bus.ProvenCaller{Person: true}, verb, name, teamrun.Options{}, false)
}
func namedCmd(cmd *cobra.Command, name string, opts teamrun.Options, fromNote bool) error {
	caller, err := proveCaller()
	if err != nil {
		if cmd.Name() == "stop" || cmd.Name() == "start" || cmd.Name() == "restart" {
			return fmt.Errorf("%w\n  fix: run it in a terminal window of your own session, or use the Team page (bashy app)", err)
		}
		return err
	}
	var r Result
	if group, _ := cmd.Flags().GetBool("with-team"); group {
		r, err = groupCommand(cmd, caller, name, opts, fromNote)
	} else {
		r, err = runNamed(cmd.Context(), caller, cmd.Name(), name, opts, fromNote)
	}
	// The first pass does no work without authority. Its restore lock
	// has been released before the owner sees the question.
	if errors.Is(err, errNeedsOwner) {
		question := map[string]string{"start": "Start ", "stop": "Stop ", "restart": "Restart ", "pause": "Pause ", "resume": "Resume "}[cmd.Name()] + r.Name + "?"
		if opts.Now {
			question += " End idle sessions immediately."
		}
		if fromNote {
			question += " Start a fresh steward conversation from the note."
		}
		o := order{}
		o.words, _ = cmd.Flags().GetString("on-instruction")
		if e := o.allow(cmd, cmd.Name()+" "+r.Name, question); e != nil {
			return e
		}
		caller.Person = true
		r, err = runNamed(cmd.Context(), caller, cmd.Name(), r.Name, opts, fromNote)
	}
	out := cmd.OutOrStdout()
	if asJSON(cmd) {
		return errors.Join(err, json.NewEncoder(out).Encode(r))
	}
	if cmd.Name() == "status" && err == nil {
		fmt.Fprintf(out, "%s: %d sessions\n", r.Name, len(r.Windows))
		for _, w := range r.Windows {
			fmt.Fprintln(out, w.ID, w.Kind, w.State, w.Activity, room.Brief(w.Task, 180))
		}
	}
	for _, msg := range r.Messages {
		fmt.Fprintln(out, msg)
	}
	return err
}

// Actions takes one snapshot for all local member cards. Operations recheck
// the actual launch when the owner confirms a choice.
func Actions() map[string][]string { return MemberActions(nil) }
func MemberActions(groups map[string]map[string]GroupOrder) map[string][]string {
	v, err := inspectNamed()
	if err != nil {
		return nil
	}
	st, err := teamrun.Load()
	enabled := err == nil && st.State == teamrun.Running
	out := map[string][]string{}
	for _, m := range v.members {
		if !m.Bench || out[m.Name] != nil {
			continue
		}
		a, n, e := v.selectName(m.Name)
		if e != nil || n != m.Name {
			continue
		}
		actions := []string{"status"}
		if enabled {
			if len(a.live) > 0 {
				if st.Held(n) {
					actions = append(actions, "resume")
				} else {
					actions = append(actions, "pause")
				}
			}
			switch {
			case slices.ContainsFunc(a.members, func(m team.Member) bool { return m.State == "leased" }):
			// The existing assignment control releases the lease.
			case len(a.live) > 0:
				actions = append(actions, "stop")
				if len(a.saved) == 0 && !slices.ContainsFunc(a.live, cannotRestart) {
					actions = append(actions, "restart")
				}
			case len(a.saved) > 0:
				if !slices.ContainsFunc(a.saved, func(s teamrun.Agent) bool { return s.Gated }) {
					actions = append(actions, "start", "resume")
				}
			case !m.Working() && !m.Turn.Active(time.Now()):
				actions = append(actions, "start")
			}
		}
		if groups != nil && enabled {
			for _, verb := range actions {
				if verb == "status" {
					continue
				}
				if plan, e := v.group(verb, n, st); e == nil && len(plan.Names) > 1 {
					if groups[n] == nil {
						groups[n] = map[string]GroupOrder{}
					}
					groups[n][verb] = plan
				}
			}
		}
		out[n] = actions
	}
	return out
}
func cannotRestart(a teamrun.Agent) bool {
	return a.Gated || a.Empty || a.Kind != "interactive" && a.Kind != "foreman" && a.Kind != "weave" && a.Kind != "steward"
}

func workerReport(w teamrun.WorkerRef, v inventory) string {
	outcome := "unknown"
	for _, a := range v.live {
		if a.ID == w.ID && a.Session == w.Session && w.Session != "" {
			outcome = "running"
		}
	}
	if outcome == "unknown" && w.Foreman != "" {
		if f, e := foreman.NewStore("", w.Foreman).LoadState(); e == nil && fmt.Sprintf("%d %s", f.ServePID, f.ServeStart) == w.Session {
			switch f.Status {
			case foreman.StatusDone:
				outcome = "finished"
			case foreman.StatusBlocked:
				outcome = "blocked"
			}
		}
	}
	return fmt.Sprintf("Worker %s: %s. %s", w.Name, outcome, room.Brief(w.Task, 200))
}

func cancelNamed(cmd *cobra.Command, raw string) error {
	st, err := teamrun.Load()
	if err != nil {
		return err
	}
	if st.Named == nil || st.Named.State != teamrun.Stopping || st.State != teamrun.Running {
		return fmt.Errorf("no individual stop is counting down. Check bashy team status %s", raw)
	}
	caller, err := proveCaller()
	if err != nil {
		return err
	}
	var pending inventory
	for _, a := range st.Named.Agents {
		if !a.Done() {
			pending.live = append(pending.live, a)
		}
	}
	selected, name, err := pending.selectName(raw)
	if err != nil {
		return err
	}
	for _, a := range selected.live {
		if e := authorized(caller, a, true); e != nil {
			if !errors.Is(e, errNeedsOwner) {
				return e
			}
			if e := new(order).allow(cmd, "stop "+name+" --cancel", "Cancel the stop of "+name+"?"); e != nil {
				return e
			}
			break
		}
	}
	agents, err := teamrun.CancelNamed(name, st.Named.Began)
	if err != nil {
		return err
	}
	tellAll(agents, "Your individual stop was cancelled. Continue your work.")
	fmt.Fprintln(cmd.OutOrStdout(), "Cancelled the stop of", name)
	return nil
}
