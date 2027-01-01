package teamrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/room"
)

const (
	DefaultLimit = 10 * time.Minute
	DefaultMax   = 30 * time.Minute
	NowLimit     = 3 * time.Minute

	settle = 10 * time.Second // from passing the door to being listed
)

// Ops reaches the real sessions.
type Ops interface {
	Ask(a Agent, text string) error
	Alive(a Agent) bool
	// Exit ends an agent in order and returns its conversation when the tool names it.
	Exit(a Agent) (conversation string, err error)
	Kill(a Agent) error
}

type Options struct {
	GroupID         string
	Named           bool
	Target          string
	By, Words, Kept string
	Limit, Max      time.Duration
	Now             bool
	Clock           func() time.Time    // tests
	Sleep           func(time.Duration) // tests
	Say             func(string)
}

// ErrCancelled ends a countdown that team stop -c called off.
var ErrCancelled = errors.New("the stop was cancelled")

// Both scopes use one file lock so a global shutdown cannot race a
// named countdown. Only the outer State controls the launch gate.
func (o Options) update(change func(*State) error) (State, error) {
	st, err := Update(func(s *State) error {
		if !o.Named {
			return change(s)
		}
		if s.State != Running {
			return ErrCancelled
		}
		if s.Named == nil {
			s.Named = &State{State: Running, Scoped: true}
		}
		return change(s.Named)
	})
	if o.Named && st.Named != nil {
		return *st.Named, err
	}
	return st, err
}

// Stop closes the computer for new agents, asks all to wrap up and ends
// them lowest rank first. It returns when none is left.
func Stop(ctx context.Context, ops Ops, list func() ([]Agent, error), o Options) (State, error) {
	if o.Clock == nil {
		o.Clock = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = time.Sleep
	}
	if o.Say == nil {
		o.Say = func(string) {}
	}
	if o.Limit <= 0 {
		o.Limit = DefaultLimit
	}
	if o.Max <= 0 {
		o.Max = DefaultMax
	}
	o.Max = max(o.Max, o.Limit)
	if o.Now {
		o.Limit, o.Max = NowLimit, NowLimit
	}
	began := o.Clock()
	var previous, waiting State
	var inherited []Agent
	// Close the door before looking who is inside: an agent that starts in
	// between would be missed.
	st, err := o.update(func(s *State) error {
		if s.State == Stopping && !s.cutOff() || !o.Named && s.State == Stopped {
			return fmt.Errorf("the agents are already %s; see: bashy team status", s.State)
		}
		previous = *s
		previous.Agents = slices.Clone(s.Agents)
		// Whom an earlier stop ended and nobody brought back yet stays on the list.
		waiting = *s
		if s.State == Stopping {
			waiting.endCutOff()
		}
		waiting.Agents = waiting.Back()
		// Take over an individual countdown atomically. Its earlier saved
		// agents are independent and remain stopped after a computer restart.
		if !o.Named && s.Named != nil && s.Named.State == Stopping {
			old := *s.Named
			old.Agents = nil
			old.State = Running
			for _, a := range s.Named.Agents {
				if a.Done() && (s.Named.Target == "" || a.Name != s.Named.Target) {
					old.Agents = append(old.Agents, a)
					continue
				}
				if a.Done() {
					waiting.Agents = append(waiting.Agents, a)
					continue
				}
				inherited = append(inherited, a)
			}
			s.Named = &old
		}
		*s = State{Away: s.Away, Named: s.Named, Pauses: s.Pauses, Groups: s.Groups, Scoped: o.Named, Target: o.Target, Agents: waiting.Agents, State: Stopping, By: o.By, Words: o.Words, Kept: o.Kept, Now: o.Now, Began: began, Max: began.Add(o.Max), Driver: os.Getpid()}
		s.DriverStart, _ = room.PIDStart(s.Driver)
		return nil
	})
	if err != nil {
		return st, err
	}
	agents, err := list()
	if err != nil {
		_, undo := o.update(func(s *State) error { *s = previous; return nil })
		return previous, errors.Join(fmt.Errorf("nothing was ended: cannot list the agents: %w", err), undo)
	}

	// Keep the verified launch from the new inventory and the note
	// from that same session. A reused name cannot inherit another note.
	for _, old := range inherited {
		found := false
		for i, a := range agents {
			if a.ID == old.ID && a.Session == old.Session {
				agents[i].Note = old.Note
				if old.Conversation != "" {
					agents[i].Conversation = old.Conversation
				}
				if old.State == Ready {
					agents[i].State = Ready
				}
				found = true
				break
			}
		}
		if !found && old.ID != o.Kept {
			agents = append(agents, old)
		}
	}
	var asking sync.WaitGroup
	defer asking.Wait()
	add := func(agents []Agent) error {
		first := 0
		st, err = o.update(func(s *State) error {
			if s.State != Stopping || !s.Began.Equal(began) {
				return ErrCancelled
			}
			first = len(s.Agents)
			for _, a := range agents {
				// A computer stop can see a display name where the named inventory
				// resolved the member. Keep the identity for this exact session.
				if p, ok := s.Pauses[a.ID]; ok && p.Session == a.Session {
					a.Name = p.Name
					a.GroupID = p.GroupID
				}
				for i := range s.Agents {
					if w := &s.Agents[i]; w.Done() && w.Back == "" && w.Runs(a) {
						w.Back = "started again during the stop" // one entry of it comes back, not two
					}
				}
				if a.State != Ready {
					a.State = Asked
				}
				a.Until = o.Clock().Add(o.Limit)
				if a.Rank == Steward || a.Until.After(s.Max) {
					a.Until = s.Max // it is asked by its own stop, when its turn comes
				}
				s.Agents = append(s.Agents, a)
			}
			return nil
		})
		if err != nil {
			return err
		}
		for n, a := range agents {
			if a.State == Ready || a.Checkpoint || a.Empty || o.Now && a.Idle || a.Rank == Steward {
				continue // an idle agent ends at once; the steward's own stop asks
			}
			asking.Go(func() {
				if err := ops.Ask(a, Request(o)); err != nil {
					_ = o.revise(began, first+n, func(x *Agent) { x.Why = "could not be asked: " + err.Error() })
				}
			})
		}
		return nil
	}
	if _, err := o.update(func(s *State) error {
		if !s.Began.Equal(began) {
			return ErrCancelled
		}
		s.Agents = slices.DeleteFunc(s.Agents, func(w Agent) bool { return slices.ContainsFunc(agents, w.Runs) })
		return nil
	}); err != nil {
		return st, err
	}
	if err := add(agents); err != nil {
		return st, err
	}
	for {
		left := false
		for rank := Worker; rank <= Assistant; rank++ {
			for i := range st.Agents {
				// Ending one agent can take a minute. Look again before the next:
				// it may have asked for more time, or the stop was called off.
				if st, err = o.counting(began); err != nil {
					return st, err
				}
				a := st.Agents[i]
				if a.Rank != rank || a.Done() {
					continue
				}
				left = true
				now, turn := o.Clock(), !slices.ContainsFunc(st.Agents, func(b Agent) bool { return !b.Done() && b.Rank < rank })
				due := !now.Before(a.Until)
				var act func() Agent
				switch {
				case !ops.Alive(a):
					act = func() Agent { return Agent{State: Ended, Why: "had already left"} }
				case a.Checkpoint, a.Empty, turn && a.Rank == Steward,
					a.State == Ready && (turn || due),
					o.Now && a.Idle && turn:
					act = func() Agent { return leave(ops, a) }
				case due:
					act = func() Agent { return kill(ops, a) }
				default:
					continue
				}
				// The record comes first: a crash in between must not lose it.
				if err := o.revise(began, i, func(x *Agent) {
					if x.Note == "" {
						x.Note = fmt.Sprintf("(written by bashy, not by the agent) ended at %s without its own note; it was working on: %s", now.Format(time.RFC3339), x.Task)
					}
				}); err != nil {
					return st, err
				}
				end := act()
				o.Say(fmt.Sprintf("%s (%s): %s%s", a.Name, RankName(a.Rank), end.State, because(end.Why)))
				if err := o.revise(began, i, func(x *Agent) {
					x.State, x.Why = end.State, end.Why
					if x.Conversation == "" {
						x.Conversation = end.Conversation
					}
				}); err != nil {
					return st, err
				}
			}
		}
		if !left {
			if o.Named {
				break
			}
			// One that was starting when the door closed shows up only now.
			if o.Clock().Sub(began) < settle {
				o.Sleep(time.Second)
				continue
			}
			late, err := list()
			if err != nil {
				o.Say("could not look for agents that were just starting: " + err.Error())
			}
			late = slices.DeleteFunc(late, func(l Agent) bool {
				return slices.ContainsFunc(st.Agents, func(a Agent) bool { return a.ID == l.ID && a.PID == l.PID && a.Start == l.Start })
			})
			if len(late) == 0 {
				break
			}
			if err := add(late); err != nil {
				return st, err
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			return st, fmt.Errorf("the countdown was interrupted: %w; go on with: bashy team stop -c, then bashy team stop", err)
		}
		o.Sleep(time.Second)
	}
	return o.update(func(s *State) error {
		if s.State != Stopping || !s.Began.Equal(began) {
			return ErrCancelled
		}
		s.State, s.Finished = Stopped, o.Clock()
		return nil
	})
}

// counting loads the record while the stop that began then still counts.
func (o Options) counting(began time.Time) (State, error) {
	st, err := Load()
	if o.Named && err == nil {
		if st.State != Running || st.Named == nil {
			return State{}, ErrCancelled
		}
		st = *st.Named
	}
	if err == nil && (st.State != Stopping || !st.Began.Equal(began)) {
		err = ErrCancelled
	}
	return st, err
}

func because(why string) string {
	if why == "" {
		return ""
	}
	return ", " + why
}

func leave(ops Ops, a Agent) Agent {
	conv, err := ops.Exit(a)
	switch {
	case !ops.Alive(a):
		return Agent{State: Ended, Conversation: conv}
	case ops.Kill(a) == nil && !ops.Alive(a):
		return Agent{State: Ended, Conversation: conv, Why: "it had wrapped up, but its program had to be stopped"}
	}
	why := "its program is still running"
	if err != nil {
		why += ": " + err.Error()
	}
	return Agent{State: Failed, Conversation: conv, Why: why}
}

func kill(ops Ops, a Agent) Agent {
	why := "no answer within the time limit"
	if a.State == Busy {
		why = "still busy at the time limit"
	}
	if err := ops.Kill(a); err != nil || ops.Alive(a) {
		return Agent{State: Failed, Why: fmt.Sprintf("%s, and it could not be stopped: %v", why, err)}
	}
	return Agent{State: Killed, Why: why}
}

// Request is what every agent is told. It is one line: a terminal takes no more.
func Request(o Options) string {
	if o.Named {
		return fmt.Sprintf("Stop only this agent. Keep your roles. Start no new work. Independent workers may finish their current assignment. Save your work and run bashy team ready --note 'done, unfinished, next step' within %s.", o.Limit)
	}
	text := fmt.Sprintf("STOP of all agents on this computer (the computer stays on), ordered by %s. Start nothing new. Let a subagent or background job end only if that takes a minute or two; stop the others and put into the note what each had done. Then commit only what you changed yourself, on your own branch (no push), release your claims, then run: bashy team ready --note 'what is done, exact commits, what is half done, the next step after the restart'. bashy then ends this session; the same conversation can be resumed. You have %s. ", o.By, o.Limit)
	if o.Now {
		return text + "There is no more time after that."
	}
	return text + "Only if stopping now would lose work: bashy team ready --more 5m --note 'why'. Without an answer you are ended by force."
}

// revise changes one entry of the stop that began then, also when it was
// called off in the meantime: who has left must stay on record.
func (o Options) revise(began time.Time, i int, change func(*Agent)) error {
	_, err := o.update(func(s *State) error {
		if !s.Began.Equal(began) || i >= len(s.Agents) {
			return ErrCancelled
		}
		change(&s.Agents[i])
		return nil
	})
	return err
}

// Answer records what an agent said to the request. more asks for time; it is
// cut at the maximum.
func Answer(ids []string, note, conversation string, more time.Duration, now time.Time) (Agent, error) {
	var got Agent
	_, err := Update(func(s *State) error {
		if s.State == Running && s.Named != nil {
			s = s.Named
		}
		if s.State != Stopping {
			return errors.New("no stop is counting down, so there is nothing to answer; see: bashy team status")
		}
		for i := len(s.Agents) - 1; i >= 0; i-- { // the newest entry of a name counts
			a := &s.Agents[i]
			for _, id := range ids {
				if id == "" || a.ID != id {
					continue
				}
				if a.Done() {
					return fmt.Errorf("%s is already %s", a.Name, a.State)
				}
				if conversation != "" {
					a.Conversation = conversation
				}
				if more > 0 {
					if s.Now {
						return errors.New("this stop gives no more time; wrap up and run: bashy team ready --note TEXT")
					}
					a.State, a.Why = Busy, note
					if until := now.Add(more); until.After(a.Until) {
						a.Until = until
					}
					if a.Until.After(s.Max) {
						a.Until = s.Max
					}
				} else {
					a.State, a.Note, a.Why = Ready, note, ""
				}
				got = *a
				return nil
			}
		}
		return errors.New("this session is not part of the stop; see: bashy team status")
	})
	return got, err
}

// Cancel calls off a countdown. Who has left stays in the list.
func Cancel(now time.Time) (State, error) {
	return Update(func(s *State) error {
		if s.State != Stopping {
			return fmt.Errorf("no stop is counting down (the agents are %s); see: bashy team status", s.State)
		}
		s.State, s.Finished = Running, now
		return nil
	})
}

// Open lets agents start again and returns the list of the last stop.
func Open() (State, error) {
	return Update(func(s *State) error {
		switch s.State {
		case Stopping:
			if !s.cutOff() {
				return errors.New("a stop is counting down; call it off with: bashy team stop -c")
			}
			s.endCutOff()
		case Paused:
			return errors.New("the agents are paused, not stopped; go on with: bashy team resume")
		}
		s.State = Running
		return nil
	})
}

// endCutOff: the stop itself was cut off, by a crash or an empty battery. Who
// was not ended yet is told apart from the living by the caller.
func (s *State) endCutOff() {
	for i := range s.Agents {
		if a := &s.Agents[i]; !a.Done() {
			a.State, a.Why = Ended, "the stop was cut off"
		}
	}
}

// cutOff: the process that counted down is gone.
func (s State) cutOff() bool {
	start, ok := room.PIDStart(s.Driver)
	return s.Driver > 0 && s.DriverStart != "" && (!room.PidAlive(s.Driver) || ok && start != s.DriverStart)
}

// Restore lists who a start, a resume or a restart brings back: those the last
// stop ended and the sessions that were cut off, without anyone who runs.
func (s State) Restore(lost, running []Agent) []Agent {
	all := s
	all.Agents = slices.Clone(s.Agents)
	for _, l := range lost {
		i := len(all.Agents) - 1 // the newest entry: an older one was replaced by it
		for i >= 0 && !all.Agents[i].same(l) {
			i--
		}
		if i < 0 {
			all.Agents = append(all.Agents, l)
		} else if old := all.Agents[i]; old.Back != "" || !old.Done() { // it ran again after that stop
			l.Rank = max(l.Rank, old.Rank)
			all.Agents[i] = l
		}
	}
	return slices.DeleteFunc(all.Back(), func(a Agent) bool {
		return slices.ContainsFunc(running, func(r Agent) bool { return a.Runs(r) })
	})
}

// Runs: r is this agent, at work.
func (a Agent) Runs(r Agent) bool { return !r.Empty && r.Rank != Worker && a.same(r) }

// same: one lasting agent. A tool the person opened without a name is told
// apart by its conversation.
func (a Agent) same(b Agent) bool {
	if a.Conversation != "" && b.Conversation != "" {
		return a.Conversation == b.Conversation
	}
	return a.Name == b.Name
}

// Back lists who a start brings back, highest rank first. One-shots and other
// workers are left to their manager, who knows whether the work is still wanted.
func (s State) Back() []Agent {
	var out []Agent
	for rank := Assistant; rank >= Worker; rank-- {
		for _, a := range s.Agents {
			if a.Rank == rank && (a.State == Ended || a.State == Killed) && a.Back == "" &&
				(a.Kind == "interactive" || a.Kind == "foreman" || a.Kind == "steward" || s.Scoped && a.Kind == "weave") && a.Name != "" && !a.Empty {
				out = append(out, a)
			}
		}
	}
	return out
}

// CameBack records what a start did with one agent. An empty how keeps it on
// the list for the next try, also when it was cut off and no stop had listed it.
func CameBack(a Agent, how string) error    { return recordReturn(a, how, false) }
func NamedReturn(a Agent, how string) error { return recordReturn(a, how, true) }
func recordReturn(a Agent, how string, named bool) error {
	_, err := Update(func(s *State) error {
		if named && s.Named != nil {
			for i, x := range s.Named.Agents {
				if x.ID == a.ID && x.Session == a.Session && x.Back == "" {
					s.Named.Agents[i].Back = how
					return nil
				}
			}
		}
		a.Back = how
		for i := len(s.Agents) - 1; i >= 0; i-- { // the newest entry: an older one was replaced by it
			if s.Agents[i].same(a) {
				s.Agents[i] = a
				return nil
			}
		}
		s.Agents = append(s.Agents, a)
		return nil
	})
	return err
}

// Pause and Resume only turn the door; the caller tells the sessions.
func Pause(by, words string, now time.Time) error {
	_, err := Update(func(s *State) error {
		if s.State != Running {
			return fmt.Errorf("the agents are already %s; see: bashy team status", s.State)
		}
		if s.Named != nil && s.Named.State == Stopping && !s.Named.cutOff() {
			return errors.New("an individual stop is in progress")
		}
		*s = State{Away: s.Away, Named: s.Named, Pauses: s.Pauses, Groups: s.Groups, State: Paused, By: by, Words: words, Began: now, Agents: s.Agents}
		return nil
	})
	return err
}

func Resume() error {
	_, err := Update(func(s *State) error {
		switch s.State {
		case Paused:
			s.State = Running
			return nil
		case Stopped:
			return errors.New("the agents are stopped, not paused; bring them back with: bashy team start")
		}
		return fmt.Errorf("the agents are not paused (%s); see: bashy team status", s.State)
	})
	return err
}

// CancelNamed compares the generation the caller authorized. Leave earlier
// saved sessions and any sessions that have already ended on the restart list.
func CancelNamed(name string, began time.Time) ([]Agent, error) {
	var pending []Agent
	_, err := Update(func(s *State) error {
		n := s.Named
		if s.State != Running || n == nil || n.State != Stopping || !n.Began.Equal(began) {
			return ErrCancelled
		}
		for _, a := range n.Agents {
			if a.Done() {
				continue
			}
			if a.Name != name {
				return errors.New("another agent is stopping")
			}
			pending = append(pending, a)
		}
		if len(pending) == 0 {
			return errors.New("no session left to cancel")
		}
		n.Agents = slices.DeleteFunc(n.Agents, func(a Agent) bool { return !a.Done() })
		n.State, n.Finished = Running, time.Now()
		return nil
	})
	return pending, err
}
