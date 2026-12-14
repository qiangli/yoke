package state

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

type GenieChange struct {
	Revision string    `json:"revision"`
	Idea     string    `json:"idea"`
	NewApp   bool      `json:"new_app,omitempty"`
	Created  time.Time `json:"created"`
	First    time.Time `json:"first,omitempty"`
	Opens    int       `json:"opens,omitempty"`
}

func window(key string, def int) int {
	if n, e := strconv.Atoi(os.Getenv(key)); e == nil && n > 0 && n <= 36500 {
		return n
	}
	return def
}

func (g *GenieChange) Due(now time.Time) bool {
	if g == nil {
		return false
	}
	if g.NewApp {
		return g.First.IsZero() && !now.Before(g.Created.AddDate(0, 0, window("BASHY_GENIE_DAYS", 30)))
	}
	return g.Opens >= window("BASHY_GENIE_OPENS", 5)
}

func GeniePending(home, app, p string) bool {
	s, e := OpenAt(home, app, p)
	if e != nil {
		return true
	}
	st, e := s.Read()
	return e != nil || st.Genie != nil && st.Genie.Revision == st.ActiveRevision
}

func GenieWeight(home, app, p, idea string) int {
	s, e := OpenAt(home, app, p)
	if e != nil {
		return -1
	}
	st, e := s.Read()
	if e != nil {
		return -1
	}
	return st.Lessons[idea]
}

// Serialize with src activation, including concurrent page and MCP opens.
func changeGenie(home, app, p string, fn func(*State) error) error {
	s, e := OpenAt(home, app, p)
	if e != nil {
		return e
	}
	if _, e = os.Stat(s.StatePath()); e != nil {
		return e
	}
	l, e := lockfile.AcquireWithin(filepath.Join(s.Dir(), ".activation.lock"), 10*time.Second, lockfile.Holder{Name: p, Intent: "record app access"})
	if e != nil {
		return e
	}
	defer l.Release()
	st, e := s.Read()
	if e != nil {
		return e
	}
	if e = fn(&st); e != nil {
		return e
	}
	return s.Write(st)
}

func StartGenie(home, app, p, rev, idea, message string, newApp bool) error {
	return changeGenie(home, app, p, func(st *State) error {
		return st.StartGenie(rev, idea, message, newApp)
	})
}

func (st *State) StartGenie(rev, idea, message string, newApp bool) error {
	if rev == "" || rev != st.ActiveRevision || st.Genie != nil && st.Genie.Revision == rev {
		return errChanged
	}
	st.clearGenie()
	st.Genie = &GenieChange{Revision: rev, Idea: idea, Created: time.Now().UTC(), NewApp: newApp}
	st.Notices = append(st.Notices, Notice{ID: "genie", Revision: rev, Message: strings.Join(strings.Fields(message), " ")})
	return nil
}

var errChanged = errors.New("app changed; reopen it to see the current version")

func (st *State) clearGenie() {
	st.Genie = nil
	kept := st.Notices[:0]
	for _, n := range st.Notices {
		if n.ID != "genie" {
			kept = append(kept, n)
		}
	}
	st.Notices = kept
}

// FinishGenie is also called by restore under its activation lock.
func (st *State) FinishGenie(result string) {
	g := st.Genie
	if g == nil {
		return
	}
	if st.Lessons == nil {
		st.Lessons = map[string]int{}
	}
	if result == "kept" {
		st.Lessons[g.Idea]++
	} else {
		st.Lessons[g.Idea] = -1
	}
	st.clearGenie()
}

func GenieAccess(home, app, p, action, rev string) (*Notice, error) {
	if action == "open" && (!AutoEnabled(home) || !GeniePending(home, app, p)) {
		return nil, nil
	}
	var notice *Notice
	kept := false
	e := changeGenie(home, app, p, func(st *State) error {
		g := st.Genie
		if g == nil || g.Revision != st.ActiveRevision {
			return errChanged
		}
		switch action {
		case "open":
			g.Opens++
			if g.NewApp && !g.First.IsZero() {
				st.FinishGenie("kept")
				kept, rev = true, g.Revision
				return nil
			}
			if g.First.IsZero() {
				g.First = time.Now().UTC()
				for _, n := range st.Notices {
					if n.ID == "genie" && n.Revision == g.Revision {
						notice = &n
						break
					}
				}
			}
		case "keep", "reached":
			if rev != g.Revision || g.First.IsZero() {
				return errChanged
			}
			st.FinishGenie("kept")
			kept = true
		default:
			return errChanged
		}
		return nil
	})
	if e == nil && kept {
		e = LogAuto(home, AutoDecision{Event: "genie", Result: "kept", Source: "genie", Principal: p, App: app, Rev: rev})
	}
	return notice, e
}
