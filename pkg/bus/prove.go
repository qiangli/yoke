package bus

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
)

// ProvenCaller is who runs this command, established from the process tree
// and the live launch records alone. Setting a variable, flag or name never
// makes a caller the person or another session; it can only refuse one. This
// keeps agents in their place; it does not stop a hostile process of the same
// account, which can also open the control sockets itself.
type ProvenCaller struct {
	Person  bool     // at a terminal the person opened, with no agent above it
	Session string   // the launched session this command runs in
	Start   string   // start time of that session's process, never empty with Session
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

var (
	errUnprovenCaller = errors.New("the caller's identity cannot be proven")
	errNoTerminal     = errors.New("no terminal window or login stands above this command (tmux, screen and an editor's terminal hide it); run it in a plain terminal window, or use the console page")
	pidStart          = room.PIDStart
)

// ProveCaller answers for the current process.
func ProveCaller() (ProvenCaller, error) {
	cards, err := room.PeekMembers()
	if err != nil {
		return ProvenCaller{}, errors.Join(errUnprovenCaller, err)
	}
	marked := principal.ResolveCaller().IsAgent()
	return proveCaller(cards, NearestAncestor, identifyProcess, marked,
		harnessAttended(os.Getpid()) && NearestAncestor(isTerminalProgram) != 0)
}

// terminalPrograms stand between a person and a shell. A process that lost its
// parents has none of them above it, so it is never taken for the person.
// Editors are left out: their agents type into the same terminals.
var terminalPrograms = []string{
	"login", "sshd", "sshd-session", "agetty", "getty", "sessionleader", // sessionleader: WSL
	"terminal", "iterm2", "ghostty", "kitty", "alacritty", "wezterm-gui", "warp",
	"gnome-terminal-server", "ptyxis-agent", "kgx", "konsole", "xterm", "xfce4-terminal", "mate-terminal",
	"lxterminal", "qterminal", "tilix", "terminator", "foot", "urxvt",
	"windowsterminal", "openconsole", "conhost", "explorer",
}

func isTerminalProgram(pid int) bool {
	name, _ := processName(pid)
	return terminalProgram(processBaseName(name))
}

func terminalProgram(name string) bool {
	for _, t := range terminalPrograms {
		// Linux keeps 15 characters of a name.
		if name == t || len(t) > 15 && name == t[:15] {
			return true
		}
	}
	return false
}

func proveCaller(cards []room.Card, walk func(func(int) bool) int, speaker func() (ProcessSpeaker, bool, error), marked, terminal bool) (ProvenCaller, error) {
	// owns says whether pid is a process of this session, and since when. A
	// record without a start time proves nothing: its number may be reused.
	owns := func(c room.Card, pid int) (string, bool) {
		if strings.HasPrefix(c.ID, "shell:") {
			return "", false // a shell's presence says nothing about who types
		}
		holder := c.PID
		if c.OwnerPID != 0 && c.SessionClaim != "" {
			holder = c.OwnerPID
		}
		now, ok := pidStart(pid)
		if !ok || now == "" || c.HolderStart == "" {
			return "", false
		}
		return c.HolderStart, pid == c.HarnessPID && c.HarnessStart == now || pid == holder && c.HolderStart == now
	}
	var caller ProvenCaller
	ambiguous := false
	walk(func(pid int) bool {
		best := 0
		for _, c := range cards {
			start, ok := owns(c, pid)
			if !ok {
				continue
			}
			// owns checked this PID's start against the matching field.
			// A dispatched harness and its mail claim match the same PID,
			// but the launch returns its runner's start for seat checks.
			const (
				peek = iota + 1
				ordinary
				launch
			)
			rank := ordinary
			switch {
			case c.Mode == "peek":
				rank = peek
			case (c.CtlSock != "" || c.HarnessPID != 0) && !strings.HasPrefix(c.ID, "instance:"):
				rank = launch
			}
			if rank == launch && best == launch && caller.Session != c.ID {
				ambiguous = true
				return true
			}
			if rank > best {
				caller.Session, caller.Start, caller.Tool = c.ID, start, c.Tool
				best = rank
			}
			caller.Names = append(caller.Names, CardNames(c)...)
		}
		return caller.Session != ""
	})
	if ambiguous {
		return ProvenCaller{}, errUnprovenCaller
	}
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
	case marked:
		return ProvenCaller{}, errUnprovenCaller
	case !terminal:
		return ProvenCaller{}, errors.Join(errUnprovenCaller, errNoTerminal)
	}
	return ProvenCaller{Person: true}, nil
}

// CardNames lists what a live session is known by. Principal is not read: it
// names who launched the session.
func CardNames(c room.Card) []string {
	names := []string{c.ID}
	if c.Member != "" {
		names = append(names, c.Member)
	}
	for _, s := range []string{c.Instance, c.ID} {
		if id, ok := ExplicitInstanceID(s); ok {
			names = append(names, id)
		}
	}
	return names
}

// OpenedByPerson: a person started this live session in their own terminal
// window. Every process above it is read; an agent among them, or no terminal
// at the top, is a no.
func OpenedByPerson(c room.Card) bool {
	start, ok := pidStart(c.PID)
	if !ok || start == "" || start != c.HolderStart || !harnessAttended(c.PID) {
		return false
	}
	tools, _ := fleet.New().Tools(true)
	names := harnessNames(tools)
	self, _ := os.Executable()
	pid := c.PID
	for range 128 {
		parent, ok := ParentProcess(pid)
		if !ok || parent <= 1 || parent == pid {
			return false
		}
		pid = parent
		name, _ := processName(pid)
		if terminalProgram(processBaseName(name)) {
			return true
		}
		exe, args := processCommand(pid)
		if strings.Contains(filepath.ToSlash(exe), "/bashy/adapters/") {
			continue // bashy's own launcher carries the tool's name
		}
		if tool, service := classifyAncestor(names, self, name, exe, args); tool != "" || service {
			return false
		}
	}
	return false
}
