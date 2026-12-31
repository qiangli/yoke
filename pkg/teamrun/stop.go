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
	By, Words, Kept string
	Limit, Max      time.Duration
	Now             bool
	Clock           func() time.Time    // tests
	Sleep           func(time.Duration) // tests
	Say             func(string)
}

// ErrCancelled ends a countdown that team stop -c called off.
var ErrCancelled = errors.New("the stop was cancelled")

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
	var previous State
	// Close the door before looking who is inside: an agent that starts in
	// between would be missed.
	st, err := Update(func(s *State) error {
		if s.State == Stopping && !s.cutOff() || s.State == Stopped {
			return fmt.Errorf("the agents are already %s; see: bashy team status", s.State)
		}
		previous = *s
		*s = State{Approval: s.Approval, State: Stopping, By: o.By, Words: o.Words, Kept: o.Kept, Now: o.Now, Began: began, Max: began.Add(o.Max), Driver: os.Getpid()}
		s.DriverStart, _ = room.PIDStart(s.Driver)
		return nil
	})
	if err != nil {
		return st, err
	}
	agents, err := list()
	if err != nil {
		_, undo := Update(func(s *State) error { *s = previous; return nil })
		return previous, errors.Join(fmt.Errorf("nothing was ended: cannot list the agents: %w", err), undo)
	}
	st, err = Update(func(s *State) error {
		for _, a := range agents {
			a.State, a.Until = Asked, began.Add(o.Limit)
			s.Agents = append(s.Agents, a)
		}
		return nil
	})
	if err != nil {
		return st, err
	}
	var asking sync.WaitGroup
	for _, a := range agents {
		if o.Now && a.Idle || a.Rank == Steward {
			continue // an idle agent ends at once; the steward's own stop asks
		}
		asking.Go(func() {
			if err := ops.Ask(a, Request(o)); err != nil {
				_ = revise(a.ID, func(x *Agent) { x.Why = "could not be asked: " + err.Error() })
			}
		})
	}
	defer asking.Wait()
	for {
		if st, err = Load(); err != nil {
			return st, err
		}
		if st.State != Stopping || !st.Began.Equal(began) {
			return st, ErrCancelled
		}
		now, left, lowest := o.Clock(), 0, Assistant+1
		for _, a := range st.Agents {
			if !a.Done() {
				left++
				lowest = min(lowest, a.Rank)
			}
		}
		if left == 0 {
			break
		}
		for _, a := range st.Agents {
			if a.Done() {
				continue
			}
			due := !now.Before(a.Until)
			var end Agent
			switch {
			case !ops.Alive(a):
				end = Agent{State: Ended, Why: "had already left"}
			case a.Rank == Steward && a.Rank <= lowest, // its own stop asks for the note, with a limit
				a.State == Ready && (a.Rank <= lowest || due),
				o.Now && a.Idle && a.Rank <= lowest:
				end = leave(ops, a)
			case due:
				end = kill(ops, a, now)
			default:
				continue
			}
			o.Say(fmt.Sprintf("%s (%s): %s%s", a.Name, RankName(a.Rank), end.State, because(end.Why)))
			if err := revise(a.ID, func(x *Agent) {
				x.State, x.Why = end.State, end.Why
				if x.Conversation == "" {
					x.Conversation = end.Conversation
				}
				if x.Note == "" {
					x.Note = fmt.Sprintf("(written by bashy, not by the agent) %s at %s; it was working on: %s", x.State, now.Format(time.RFC3339), x.Task)
				}
			}); err != nil {
				return st, err
			}
		}
		if err := ctx.Err(); err != nil {
			return st, fmt.Errorf("the countdown was interrupted: %w; go on with: bashy team stop -c, then bashy team stop", err)
		}
		o.Sleep(time.Second)
	}
	return Update(func(s *State) error {
		s.State, s.Finished = Stopped, o.Clock()
		return nil
	})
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

func kill(ops Ops, a Agent, now time.Time) Agent {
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
	text := fmt.Sprintf("STOP of all agents on this computer (the computer stays on), ordered by %s. Start nothing new. Stop your background jobs, commit only what you changed yourself, on your own branch (no push), release your claims, then run: bashy team ready --note 'what is done, exact commits, what is half done, the next step after the restart'. bashy then ends this session; the same conversation can be resumed. You have %s. ", o.By, o.Limit)
	if o.Now {
		return text + "There is no more time after that."
	}
	return text + "Only if stopping now would lose work: bashy team ready --more 5m --note 'why'. Without an answer you are ended by force."
}

func revise(id string, change func(*Agent)) error {
	_, err := Update(func(s *State) error {
		for i := range s.Agents {
			if s.Agents[i].ID == id {
				change(&s.Agents[i])
				return nil
			}
		}
		return fmt.Errorf("%s is not part of this stop", id)
	})
	return err
}

// Answer records what an agent said to the request. more asks for time; it is
// cut at the maximum.
func Answer(ids []string, note, conversation string, more time.Duration, now time.Time) (Agent, error) {
	var got Agent
	_, err := Update(func(s *State) error {
		if s.State != Stopping {
			return errors.New("no stop is counting down, so there is nothing to answer; see: bashy team status")
		}
		for i := range s.Agents {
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
			// The stop itself was cut off, by a crash or an empty battery. Who was
			// not ended yet is told apart from the living by the caller.
			for i := range s.Agents {
				if a := &s.Agents[i]; !a.Done() {
					a.State, a.Why = Ended, "the stop was cut off"
				}
			}
		case Paused:
			return errors.New("the agents are paused, not stopped; go on with: bashy team resume")
		}
		s.State = Running
		return nil
	})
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
		i := slices.IndexFunc(all.Agents, func(a Agent) bool { return a.same(l) })
		if i < 0 {
			all.Agents = append(all.Agents, l)
		} else if old := all.Agents[i]; old.Back != "" || !old.Done() { // it ran again after that stop
			l.Rank = max(l.Rank, old.Rank)
			all.Agents[i] = l
		}
	}
	return slices.DeleteFunc(all.Back(), func(a Agent) bool {
		return slices.ContainsFunc(running, func(r Agent) bool { return !r.Empty && r.Rank != Worker && a.same(r) })
	})
}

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
				(a.Kind == "interactive" || a.Kind == "foreman" || a.Kind == "steward") && a.Name != "" && !a.Empty {
				out = append(out, a)
			}
		}
	}
	return out
}

// CameBack records what a start did with one agent. An empty how keeps it on
// the list for the next try, also when it was cut off and no stop had listed it.
func CameBack(a Agent, how string) error {
	_, err := Update(func(s *State) error {
		a.Back = how
		for i := range s.Agents {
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
		*s = State{Approval: s.Approval, State: Paused, By: by, Words: words, Began: now, Agents: s.Agents}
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
