package bus

import (
	"errors"
	"os"
	"strings"

	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
	"golang.org/x/term"
)

// ProvenCaller is who runs this command, established from the process tree
// and the live launch records alone. No environment variable, flag or name
// can make a caller the person or another session; one can only refuse it.
type ProvenCaller struct {
	Person  bool     // a plain terminal with no agent above it
	Session string   // the launched session this command runs in
	Names   []string // what that session is known by: id, member, instance
	Tool    string   // the agent tool, when no launch record names a session
}

func (c ProvenCaller) String() string {
	switch {
	case c.Person:
		return "person"
	case c.Session != "":
		return c.Session
	}
	return c.Tool
}

var errUnprovenCaller = errors.New("the caller's identity cannot be proven")

// ProveCaller answers for the current process.
func ProveCaller() (ProvenCaller, error) {
	cards, err := room.PeekMembers()
	if err != nil {
		return ProvenCaller{}, errors.Join(errUnprovenCaller, err)
	}
	marked := principal.ResolveCaller().IsAgent()
	return proveCaller(cards, NearestAncestor, identifyProcess, marked, term.IsTerminal(int(os.Stdin.Fd())))
}

func proveCaller(cards []room.Card, walk func(func(int) bool) int, speaker func() (ProcessSpeaker, bool, error), marked, tty bool) (ProvenCaller, error) {
	owns := func(c room.Card, pid int) bool {
		if strings.HasPrefix(c.ID, "shell:") {
			return false // a shell's presence says nothing about who types
		}
		start := ""
		switch pid {
		case c.HarnessPID:
			start = c.HarnessStart
		case c.PID:
			start = c.HolderStart
		case c.OwnerPID:
		default:
			return false
		}
		if start != "" {
			now, ok := room.PIDStart(pid)
			return ok && now == start
		}
		return true
	}
	var caller ProvenCaller
	walk(func(pid int) bool {
		for _, c := range cards {
			if !owns(c, pid) {
				continue
			}
			if caller.Session == "" {
				caller.Session, caller.Tool = c.ID, c.Tool
			}
			caller.Names = append(caller.Names, CardNames(c)...)
		}
		return caller.Session != ""
	})
	if caller.Session != "" {
		return caller, nil
	}
	s, ok, err := speaker()
	switch {
	case err != nil:
		return ProvenCaller{}, errors.Join(errUnprovenCaller, err)
	case ok && s.Channel == "service":
		return ProvenCaller{}, errUnprovenCaller
	case ok && s.Channel != "":
		return ProvenCaller{Tool: s.Channel}, nil
	case ok:
		return ProvenCaller{Tool: s.Name, Names: []string{s.Name}}, nil
	case marked || !tty:
		return ProvenCaller{}, errUnprovenCaller
	}
	return ProvenCaller{Person: true}, nil
}

// CardNames lists what a live session is known by.
func CardNames(c room.Card) []string {
	names := []string{c.ID}
	if c.Member != "" {
		names = append(names, c.Member)
	}
	for _, s := range []string{c.Principal, c.ID} {
		if id, ok := ExplicitInstanceID(s); ok {
			names = append(names, id)
		}
	}
	return names
}
