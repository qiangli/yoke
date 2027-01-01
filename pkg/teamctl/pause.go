package teamctl

import (
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/foreman"
	"github.com/qiangli/yoke/pkg/teamrun"
)

var tellPause = func(a teamrun.Agent, msg string) error { return live{}.Ask(a, msg) }

func changePause(caller bus.ProvenCaller, verb string, v inventory, r Result, groupID string) (Result, error) {
	if len(v.live) == 0 {
		return r, errors.New("no open session to pause or resume")
	}
	for _, a := range v.live {
		if err := authorized(caller, a, true); err != nil {
			return r, err
		}
	}
	if verb == "pause" {
		_, err := teamrun.Update(func(s *teamrun.State) error {
			if s.State != teamrun.Running {
				return teamrun.ErrCancelled
			}
			if s.Pauses == nil {
				s.Pauses = map[string]teamrun.PauseRequest{}
			}
			for _, a := range v.live {
				if _, ok := s.PauseFor(a); !ok {
					start := a.Start
					if c, e := card(a); e == nil {
						start = c.HolderStart
					}
					s.Pauses[a.ID] = teamrun.PauseRequest{GroupID: groupID, Name: a.Name, ID: a.ID, Session: a.Session, Start: start, Token: rand.Text()}
				}
			}
			return nil
		})
		if err != nil {
			return r, err
		}
	}
	var trouble error
	for _, a := range v.live {
		st, e := teamrun.Load()
		if e != nil {
			return r, e
		}
		if st.State != teamrun.Running {
			return r, teamrun.ErrCancelled
		}
		p, ok := st.PauseFor(a)
		if !ok || groupID != "" && p.GroupID != groupID {
			continue
		}
		msg := resumeBrief(a, "The pause is over. Continue your work in this session.")
		if verb == "pause" {
			if p.Ready {
				r.Messages = append(r.Messages, a.ID+" paused")
				continue
			}
			msg = "Pause at the next safe point. Start nothing new. Run bashy team pause --ack " + p.Token + " then wait here for resume."
		}
		if a.Foreman != "" {
			if !sameProcess(a) {
				return r, errors.New("foreman changed")
			}
			_, e = foreman.SendCommand("", a.Foreman, foreman.Command{Verb: verb, Target: a.ID, Message: p.Token})
		} else {
			e = tellPause(a, msg)
		}
		if e != nil {
			trouble = errors.Join(trouble, fmt.Errorf("%s was not reached: %w", a.ID, e))
			if verb != "resume" || p.Ready {
				continue
			}
			// A pending request can be withdrawn even when the session never heard it.
			_, clearErr := teamrun.Update(func(s *teamrun.State) error {
				if current, ok := s.PauseFor(a); ok && !current.Ready && current.Token == p.Token {
					delete(s.Pauses, a.ID)
				}
				return nil
			})
			trouble = errors.Join(trouble, clearErr)
			continue
		}
		if verb == "resume" {
			_, e = teamrun.Update(func(s *teamrun.State) error {
				if s.State != teamrun.Running || s.Pauses[a.ID].Token != p.Token {
					return teamrun.ErrCancelled
				}
				delete(s.Pauses, a.ID)
				return nil
			})
			if e != nil {
				return r, e
			}
			r.Messages = append(r.Messages, a.ID+" resumed")
		} else {
			r.Messages = append(r.Messages, a.ID+" pause requested")
		}
	}
	return r, trouble
}
