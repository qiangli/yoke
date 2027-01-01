package teamctl

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
	"github.com/spf13/cobra"
)

// Keep the identities separate from the display names shown for approval.
type GroupOrder struct {
	Generation string   `json:"generation,omitempty"`
	Name       string   `json:"name"`
	Action     string   `json:"action"`
	Names      []string `json:"names"`
	Question   string   `json:"question"`
}

func (v inventory) leased(name, id string) bool {
	return slices.ContainsFunc(v.members, func(m team.Member) bool {
		return m.Name == name && m.State == "leased" && (id == "" || id == m.Session)
	})
}

func (v inventory) display(n string) string {
	for _, m := range v.members {
		if m.Name == n && m.Nick != "" {
			return m.Nick
		}
	}
	return n
}
func (v inventory) group(verb, raw string, st teamrun.State) (GroupOrder, error) {
	_, name, e := v.selectName(raw)
	if e != nil {
		return GroupOrder{}, e
	}
	p := GroupOrder{Name: name, Action: verb}
	switch verb {
	case "pause", "stop", "restart":
		visiting := map[string]bool{}
		var add func(string) error
		add = func(n string) error {
			if visiting[n] {
				return errors.New("cycle in the team")
			}
			if slices.Contains(p.Names, n) {
				return nil
			}
			visiting[n] = true
			for _, a := range v.live {
				if a.Name != n {
					continue
				}
				for _, w := range a.Workers {
					if !v.leased(w.Name, w.ID) && !slices.ContainsFunc(v.live, func(x teamrun.Agent) bool {
						return x.Name == w.Name && x.ID == w.ID && (w.Session == "" || w.Session == x.Session) && !x.Empty
					}) {
						continue
					}
					if err := add(w.Name); err != nil {
						return err
					}
				}
			}
			delete(visiting, n)
			p.Names = append(p.Names, n)
			return nil
		}
		if e = add(name); e != nil {
			return p, e
		}
	case "resume", "start":
		g, ok := st.Groups[name]
		if !ok || verb == "start" && g.Verb == "pause" {
			return p, errors.New("no matching team order to restore")
		}
		p.Generation = g.ID
		p.Names = slices.Clone(g.Names)
		slices.Reverse(p.Names)
	default:
		return p, errors.New("unknown team action")
	}
	var workers []string
	for _, n := range p.Names {
		if n != name {
			workers = append(workers, v.display(n))
		}
	}
	p.Question = strings.ToUpper(verb[:1]) + verb[1:] + " " + v.display(name) + " and the team"
	if len(workers) > 0 {
		p.Question += ": " + strings.Join(workers, ", ")
	}
	p.Question += "?"
	return p, nil
}

func PreviewGroup(verb, name string) (GroupOrder, error) {
	v, err := inspectNamed()
	if err != nil {
		return GroupOrder{}, err
	}
	st, err := teamrun.Load()
	if err != nil {
		return GroupOrder{}, err
	}
	return v.group(verb, name, st)
}

func groupCommand(cmd *cobra.Command, caller bus.ProvenCaller, name string, opts teamrun.Options, fromNote bool) (Result, error) {
	var r Result
	p, e := PreviewGroup(cmd.Name(), name)
	if e != nil {
		return r, e
	}
	if opts.Now {
		p.Question += " End idle sessions immediately."
	}
	if fromNote {
		p.Question += " Start a fresh steward conversation from the note."
	}
	if caller.Person {
		fmt.Fprint(cmd.ErrOrStderr(), p.Question, " [yes/no] ")
		var answer string
		if _, e = fmt.Fscanln(cmd.InOrStdin(), &answer); e != nil || answer != "yes" {
			return r, errors.New("team order declined")
		}
	} else {
		if _, ok := mayOrder(caller); !ok {
			return r, errors.New("ask your supervisor or the personal assistant to request this team order")
		}
		if _, e = ownerYes(cmd.Context(), "team:"+cmd.Name()+" "+p.Name+" --with-team", p.Question, func(a ask.Request) { fmt.Fprintln(cmd.ErrOrStderr(), "Waiting for the owner in Needs you", a.ID) }); e != nil {
			return r, e
		}
	}
	caller.Person = true
	return runGroup(cmd.Context(), caller, p, opts, fromNote)
}

func OwnerGroup(ctx context.Context, p GroupOrder) (Result, error) {
	return runGroup(ctx, bus.ProvenCaller{Person: true}, p, teamrun.Options{}, false)
}
func runGroup(ctx context.Context, caller bus.ProvenCaller, p GroupOrder, opts teamrun.Options, fromNote bool) (r Result, err error) {
	r.Name = p.Name
	release, e := teamrun.Restoring()
	if e != nil {
		return r, e
	}
	defer release()
	v, e := inspectNamed()
	if e != nil {
		return r, e
	}
	_, e = teamrun.Update(func(s *teamrun.State) error {
		if s.State != teamrun.Running {
			return teamrun.ErrCancelled
		}
		s.CloseGroup(slices.Clone(p.Names))
		for _, a := range v.live {
			if slices.Contains(p.Names, a.Name) {
				if caller.Session != "" && caller.Session == a.ID {
					return errors.New("ask your supervisor or the personal assistant to run this team order")
				}
				s.Closing = append(s.Closing, a.ID)
			}
		}
		return nil
	})
	if e != nil {
		return r, e
	}
	defer func() {
		_, e := teamrun.Update(func(s *teamrun.State) error { s.CloseGroup(nil); return nil })
		err = errors.Join(err, e)
	}()
	current, e := PreviewGroup(p.Action, p.Name)
	if e != nil {
		return r, e
	}
	if current.Name != p.Name || current.Generation != p.Generation {
		return r, errors.New("agent changed, ask again")
	}
	for _, n := range current.Names {
		if !slices.Contains(p.Names, n) {
			return r, fmt.Errorf("%s joined the team, ask again", v.display(n))
		}
	}
	verb := p.Action
	if verb == "restart" {
		verb = "stop"
	}
	restore := verb == "resume" || verb == "start"
	if restore {
		state, e := teamrun.Load()
		if e != nil {
			return r, e
		}
		opts.GroupID = state.Groups[p.Name].ID
		if opts.GroupID == "" {
			return r, errors.New("team order expired")
		}
	} else {
		opts.GroupID = rand.Text()
		st, e := teamrun.Load()
		if e != nil {
			return r, e
		}
		if p.Action == "restart" {
			for _, name := range current.Names {
				target, _, e := v.selectName(name)
				if e == nil && !st.Held(name) && (target.leased(name, "") || len(target.saved) > 0 || slices.ContainsFunc(target.live, cannotRestart)) {
					return r, fmt.Errorf("%s requires manual restart", name)
				}
			}
		}
		if g, exists := st.Groups[p.Name]; exists && st.HasGroup(g.ID) {
			return r, errors.New("restore the previous team order first")
		}
	}
	apply := func(verb, n string) error {
		result, e := runLocked(ctx, caller, verb, n, opts, fromNote && n == p.Name)
		for _, msg := range result.Messages {
			r.Messages = append(r.Messages, n+": "+msg)
		}
		if e != nil {
			return fmt.Errorf("%s: %w", n, e)
		}
		return nil
	}
	for _, n := range current.Names {
		snapshot, e := inspectNamed()
		if e != nil {
			return r, e
		}
		target, _, lookup := snapshot.selectName(n)
		st, e := teamrun.Load()
		if e != nil {
			return r, e
		}
		if !restore {
			if n != p.Name && (lookup != nil || len(target.live) == 0 && !target.leased(n, "") || st.Held(n)) {
				continue
			}
			if p.Action == "restart" && (target.leased(n, "") || len(target.saved) > 0 || slices.ContainsFunc(target.live, cannotRestart)) {
				return r, fmt.Errorf("%s requires manual restart", n)
			}
		} else if lookup != nil || !st.Held(n) && len(target.saved) == 0 {
			continue
		}
		if !restore {
			plan, e := snapshot.group(p.Action, p.Name, st)
			if e != nil {
				return r, e
			}
			for _, member := range plan.Names {
				if !slices.Contains(p.Names, member) {
					return r, fmt.Errorf("%s joined the team, ask again", snapshot.display(member))
				}
			}
			if !slices.Contains(plan.Names, n) {
				continue
			}
		}
		if e = apply(verb, n); e != nil {
			fresh, check := inspectNamed()
			if n == p.Name || restore || check != nil || fresh.leased(n, "") || slices.ContainsFunc(fresh.live, func(a teamrun.Agent) bool { return a.Name == n && !a.Empty }) {
				return r, errors.Join(e, check)
			}
			continue
		}
		if !restore {
			_, e = teamrun.Update(func(s *teamrun.State) error {
				if s.State != teamrun.Running {
					return teamrun.ErrCancelled
				}
				if s.Groups == nil {
					s.Groups = map[string]teamrun.Group{}
				}
				g := s.Groups[p.Name]
				if g.ID != opts.GroupID {
					g = teamrun.Group{ID: opts.GroupID}
				}
				g.Verb = verb
				g.Names = append(g.Names, n)
				s.Groups[p.Name] = g
				return nil
			})
			if e != nil {
				return r, e
			}
			if verb == "pause" && n != p.Name {
				if e = awaitPause(ctx, target.live); e != nil {
					return r, e
				}
			}
		}
	}
	if p.Action == "restart" {
		st, e := teamrun.Load()
		if e != nil {
			return r, e
		}
		for i := len(st.Groups[p.Name].Names) - 1; i >= 0; i-- {
			n := st.Groups[p.Name].Names[i]
			if e = apply("start", n); e != nil {
				return r, e
			}
		}
	}
	if restore || p.Action == "restart" {
		_, err = teamrun.Update(func(s *teamrun.State) error { delete(s.Groups, p.Name); return nil })
	}
	return r, err
}
func awaitPause(ctx context.Context, agents []teamrun.Agent) error {
	ctx, cancel := context.WithTimeout(ctx, teamrun.DefaultLimit)
	defer cancel()
	for _, a := range agents {
		for {
			s, e := teamrun.Load()
			if e != nil {
				return e
			}
			if s.State != teamrun.Running {
				return teamrun.ErrCancelled
			}
			if p, ok := s.PauseFor(a); ok && p.Ready {
				break
			}
			v, e := inspectNamed()
			if e != nil {
				return e
			}
			if !v.leased(a.Name, a.ID) && !slices.ContainsFunc(v.live, func(x teamrun.Agent) bool { return x.ID == a.ID && x.Session == a.Session && !x.Empty }) {
				break
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("%s has not confirmed pause: %w", a.Name, ctx.Err())
			case <-time.After(300 * time.Millisecond):
			}
		}
	}
	return nil
}
