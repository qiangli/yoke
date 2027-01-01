package team

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/teamrun"
)

const managerGrace = 30 * time.Minute

// CheckManagers runs on the existing heartbeat and inbox sweeps, including
// when no approval is pending. A failed snapshot never proves absence.
func CheckManagers(now time.Time, owner string) error {
	if role.SprintSeats == nil {
		return nil
	}
	awake, e := awakeTime()
	if e != nil {
		return e
	}
	return observeManagers(now, awake, owner)
}

type presence struct {
	open, lost map[string]bool
}

func readPresence(now time.Time, checkOpen bool) (presence, error) {
	var p presence
	lost, err := teamrun.PeekLost(now)
	if err != nil || !checkOpen && len(lost) == 0 {
		return p, err
	}
	cards, err := room.PeekMembers()
	if err != nil {
		return p, err
	}
	p.open, p.lost = map[string]bool{}, map[string]bool{}
	for _, a := range lost {
		if a.PID > 0 && !room.PidAlive(a.PID) {
			p.lost[normAgent(a.Name)] = true
		}
	}
	for _, c := range PageCards(cards, now) {
		for _, name := range []string{c.Member, c.Nick, c.ID, c.Principal} {
			if name != "" {
				p.open[normAgent(name)] = true
			}
		}
		if c.Instance != "" {
			p.open["instance/"+c.Instance] = true
		}
	}
	return p, nil
}

// A pause applies across all windows. Otherwise one open window outweighs
// an expired lease, a dead process or a saved session from an earlier stop.
func (p presence) absent(s teamrun.State, live role.Liveness, names ...string) bool {
	for _, name := range names {
		if s.Held(name) {
			return true
		}
	}
	for _, name := range names {
		if p.open[normAgent(name)] {
			return false
		}
	}
	if live == role.LivenessLapsed {
		return true
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		if p.lost[normAgent(name)] {
			return true
		}
		for _, scope := range []*teamrun.State{s.Named, &s} {
			if scope == nil {
				continue
			}
			for _, a := range scope.Back() {
				if sameAgent(name, a.Name) || name == a.ID {
					return true
				}
			}
		}
	}
	return false
}

func observeManagers(now time.Time, awake time.Duration, owner string) error {
	st, e := teamrun.Load()
	if e != nil || st.State != teamrun.Running {
		return e
	}
	seats, e := role.SprintSeats(now)
	if e != nil {
		return e
	}
	present, e := readPresence(now, true)
	if e != nil {
		return e
	}
	active := false
	for _, seat := range seats {
		if seat.Open && !seat.Ended && seat.Holder != "" && present.absent(st, seat.Liveness, seat.Holder) {
			active = true
			break
		}
	}
	if !active && len(st.Away) == 0 {
		return nil
	}
	var due []int64
	st, e = teamrun.Update(func(s *teamrun.State) error {
		if s.State != teamrun.Running {
			return nil
		}
		next := map[int64]teamrun.ManagerAbsence{}
		for _, seat := range seats {
			if !seat.Open || seat.Ended || seat.Column == "done" || seat.Holder == "" {
				continue
			}
			a := s.Away[seat.Number]
			if a.Holder != seat.Holder || a.Instance != seat.HolderInstance {
				a = teamrun.ManagerAbsence{}
			}
			if !present.absent(*s, seat.Liveness, seat.Holder) {
				if seat.Liveness == role.LivenessUnknown && !present.open[normAgent(seat.Holder)] && a.Key != "" {
					a.Last = 0
					next[seat.Number] = a
				}
				continue
			}
			if a.Key == "" {
				a = teamrun.ManagerAbsence{Holder: seat.Holder, Instance: seat.HolderInstance, Key: rand.Text()}
			}
			// Concurrent sweeps can reach the lock out of sample order.
			if a.Last > awake && a.Last-awake < time.Minute {
				next[seat.Number] = a
				continue
			}
			if a.Last > 0 && awake > a.Last {
				a.Elapsed += awake - a.Last
			}
			a.Last = awake
			if a.Elapsed >= managerGrace && !a.Notified {
				due = append(due, seat.Number)
			}
			next[seat.Number] = a
		}
		s.Away = next
		return nil
	})
	if e != nil {
		return e
	}
	var result error
	for _, id := range due {
		result = errors.Join(result, stepIn(id, st.Away[id], now, owner))
	}
	return result
}

func stepIn(id int64, a teamrun.ManagerAbsence, now time.Time, owner string) error {
	// Check again at delivery, outside the team lock. A concurrent sweep uses
	// the same durable notice key even if this process dies after append.
	g, e := loadGraph(now)
	if e != nil {
		return e
	}
	link := g[fmt.Sprintf("conductor:%d", id)]
	st, e := teamrun.Load()
	if e != nil {
		return e
	}
	present, e := readPresence(now, true)
	if e != nil {
		return e
	}
	if st.State != teamrun.Running || st.Away[id].Key != a.Key || link.ended || link.Holder != a.Holder || link.instance != a.Instance || !present.absent(st, link.Liveness, a.Holder) {
		return nil
	}
	to := owner
	for _, label := range []string{"steward", "assistant"} {
		entry := g[label]
		if entry.seatSkip() == "" && !present.officerAway(st, entry) && !sameAgent(entry.Holder, a.Holder) {
			to = entry.address()
			break
		}
	}
	body := fmt.Sprintf("Sprint %d: %s has been away for 30 minutes. Please look after running work and answer workers’ questions within your existing authority until %s returns. Check bashy team status %s and bashy approve list. Leave the sprint and lease with the manager. Only propose a replacement to the owner.", id, a.Holder, a.Holder, a.Holder)
	_, e = bus.PostMessageOnce(context.Background(), "manager-away-"+a.Key, bus.Post{From: "bashy", To: to, Body: body})
	if e != nil {
		return e
	}
	_, e = teamrun.Update(func(s *teamrun.State) error {
		if current := s.Away[id]; current.Key == a.Key {
			current.Notified = true
			current.Recipient = to
			s.Away[id] = current
		}
		return nil
	})
	return e
}

func (p presence) officerAway(st teamrun.State, l Link) bool {
	names := []string{l.Holder, l.address()}
	if l.Label == "steward" {
		names = append(names, RunningSteward())
	}
	return p.absent(st, l.Liveness, names...)
}
