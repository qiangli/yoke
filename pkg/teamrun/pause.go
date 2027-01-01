package teamrun

import (
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/qiangli/yoke/pkg/room"
)

// PauseRequest belongs to a particular process and request. A late answer
// cannot acknowledge a second pause, even in the same conversation.
type PauseRequest struct {
	GroupID                         string `json:"group_id,omitempty"`
	Name, ID, Session, Start, Token string
	Ready                           bool
}

func (s State) PauseFor(a Agent) (PauseRequest, bool) {
	p, ok := s.Pauses[a.ID]
	return p, ok && p.Session == a.Session && p.Name == a.Name
}

func Acknowledge(id, start, token string) error {
	_, err := Update(func(s *State) error {
		p, ok := s.Pauses[id]
		if s.State != Running || !ok || start == "" || p.Start != start || token == "" || token != p.Token {
			return errors.New("no matching pause request for this session")
		}
		p.Ready = true
		s.Pauses[id] = p
		return nil
	})
	return err
}

// Group remembers only members changed by a single approved order.
type Group struct {
	ID    string
	Verb  string
	Names []string
}

func (s State) Held(name string) bool {
	if name == "" {
		return false
	}
	for _, p := range s.Pauses {
		if strings.EqualFold(p.Name, name) || p.ID == name {
			return true
		}
	}
	return false
}
func (s *State) CloseGroup(names []string) {
	s.Closing = names
	s.ClosingPID = os.Getpid()
	s.ClosingStart, _ = room.PIDStart(s.ClosingPID)
	if len(names) == 0 {
		s.ClosingPID = 0
		s.ClosingStart = ""
	}
}
func (s State) BlockedCaller(id string) bool {
	if id == "" {
		return false
	}
	return s.Held(id) || slices.Contains(s.Closing, id) && !(State{Driver: s.ClosingPID, DriverStart: s.ClosingStart}).cutOff()
}

type pausedMember string

func (n pausedMember) Error() string {
	return string(n) + " is paused; go on with: bashy team resume " + string(n)
}
func (n pausedMember) Unwrap() error { return ErrPaused }

func (s State) BlockReason(name string) error {
	for _, p := range s.Pauses {
		if p.ID == name || strings.EqualFold(p.Name, name) {
			return pausedMember(p.Name)
		}
	}
	return errors.New("another team order is running")
}
func MayLaunch(names ...string) error {
	st, err := Load()
	if err != nil {
		return err
	}
	if err := st.canStart(); err != nil {
		return err
	}
	for _, n := range names {
		if st.Held(n) {
			return st.BlockReason(n)
		}
	}
	return nil
}

// A plain named return can finish a group one member at a time.
func (s State) HasGroup(id string) bool {
	if id == "" {
		return false
	}
	for _, p := range s.Pauses {
		if p.GroupID == id {
			return true
		}
	}
	if s.Named != nil {
		for _, a := range s.Named.Back() {
			if a.GroupID == id {
				return true
			}
		}
	}
	return false
}
