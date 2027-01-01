// Package teamctl is `bashy team stop|start|restart|pause|resume|status|ready`:
// the rules of package teamrun applied to the real sessions of this computer.
package teamctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/foreman"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
)

const (
	exitWait    = 15 * time.Second
	idleSilence = 30 * time.Second // a working terminal redraws all the time
	stewardWait = 5 * time.Minute
)

// sessions lists the agents bashy runs here, without the caller's own. A
// vendor window the person opened without bashy has no launch record: it is
// not ours to end.
func sessions(self bus.ProvenCaller, now time.Time) ([]teamrun.Agent, error) {
	cards, err := room.PeekMembers()
	if err != nil {
		return nil, err
	}
	services, err := foreman.List("")
	if err != nil {
		return nil, err
	}
	tracked, err := teamrun.Tracked()
	if err != nil {
		return nil, err
	}
	roles := team.HostRoles(now)
	managers := map[string]bool{}
	if role.SprintSeats != nil {
		seats, err := role.SprintSeats(now)
		if err != nil {
			return nil, err
		}
		for _, s := range seats {
			if s.Open && !s.Ended && s.Liveness == role.LivenessLive {
				managers[s.Holder], managers[s.HolderInstance] = true, true
			}
		}
	}
	delete(managers, "")
	var out []teamrun.Agent
	seen := map[int]bool{}
	for _, c := range cards {
		if c.Mode == "shell" || strings.HasPrefix(c.ID, "instance:") || c.SessionClaim != "" && c.CtlSock == "" || c.LeaseUntil != "" || isSelf(self, c) {
			if isSelf(self, c) {
				seen[c.PID] = true
			}
			continue
		}
		a := teamrun.Agent{ID: c.ID, Name: c.Nick, Kind: c.Mode, Tool: c.Tool, Binding: c.Binding, Task: c.Task, Cwd: c.Cwd, Log: c.LogPath, PID: c.PID, Start: c.HolderStart, Session: sessionOf(c)}
		if c.Mode == "interactive" && c.SessionClaim != "" {
			a.MailInstance, _ = bus.ExplicitInstanceID(c.Principal)
		}
		a.Gated = c.Mode == "interactive" // unless its record says that it asked nobody
		if a.Name == "" {
			a.Name = c.ID
		}
		for _, f := range services {
			if f.ServePID == c.PID && f.ServePID != 0 && !f.Stopped {
				a.Foreman = f.ID
				a.Unsafe, a.Sandbox, a.Roots, a.Limit = f.AllowUnsafe, f.Sandbox, f.WritableRoots, f.MaxRuntime
				if a.Task == "" || a.Task == f.ID {
					a.Task = f.Goal
				}
				if a.Log == "" { // the card of a foreman's agent names no log
					a.Log = foreman.NewStore("", f.ID).LogPath()
				}
			}
		}
		if a.Foreman == "" {
			if c.HarnessPID > 0 { // a one-shot's PID is its launcher, which can be the page server
				a.PID, a.Start = c.HarnessPID, c.HarnessStart
			} else if c.Mode != "interactive" && c.Mode != "steward" || c.Events {
				a.PID, a.Start = 0, "" // only the host of the session is known, which can be a service: nothing here may be killed
			}
		}
		for _, t := range tracked {
			if t.ID == c.ID && (t.PID == c.PID) {
				a.Conversation, a.Unsafe, a.Gated, a.Sandbox, a.Roots = t.Conversation, t.Unsafe, t.Gated, t.Sandbox, t.Roots
			}
		}
		held := roles(c.ID, c.Nick, c.Member, c.Instance)
		switch {
		case c.Mode == "oneshot" || c.Mode == "weave" || c.Mode == "meet":
			a.Rank = teamrun.Worker
		case slices.Contains(held, "assistant"):
			a.Rank = teamrun.Assistant
		case slices.Contains(held, "steward") || c.Mode == "steward":
			a.Rank, a.Kind = teamrun.Steward, "steward"
		case slices.Contains(held, "deputy") || managers[c.Nick] || managers[c.ID] || managers[c.Instance] || c.Mode == "foreman" || c.Mode == "interactive":
			a.Rank = teamrun.Manager
		}
		a.Idle = c.CtlSock != "" && silent(a.Log, now)
		seen[c.PID] = true
		out = append(out, a)
	}
	// A service whose agent has left holds nothing but memory.
	for _, f := range services {
		if f.Stopped || f.ServePID <= 0 || seen[f.ServePID] || f.ServeStart == "" {
			continue
		}
		if start, ok := room.PIDStart(f.ServePID); ok && start == f.ServeStart && room.PidAlive(f.ServePID) {
			out = append(out, teamrun.Agent{ID: "foreman:" + f.ID, Name: f.Agent, Kind: "foreman", Foreman: f.ID, Task: f.Goal, Cwd: f.Cwd, PID: f.ServePID, Start: f.ServeStart, Idle: true, Empty: true})
		}
	}
	return out, nil
}

func isSelf(self bus.ProvenCaller, c room.Card) bool {
	if self.Session == "" {
		return false
	}
	return slices.ContainsFunc(bus.CardNames(c), func(n string) bool {
		return strings.EqualFold(n, self.Session) || slices.ContainsFunc(self.Names, func(own string) bool { return strings.EqualFold(n, own) })
	})
}

func silent(log string, now time.Time) bool {
	st, err := os.Stat(log)
	return err == nil && now.Sub(st.ModTime()) >= idleSilence
}

type live struct{ self bus.ProvenCaller }

func cardOf(id string) (room.Card, error) {
	cards, err := room.PeekMembers()
	if err != nil {
		return room.Card{}, err
	}
	if i := slices.IndexFunc(cards, func(c room.Card) bool { return c.ID == id }); i >= 0 {
		return cards[i], nil
	}
	return room.Card{}, fmt.Errorf("%s has left", id)
}

// sessionOf tells one session from a later one with the same name.
func sessionOf(c room.Card) string { return fmt.Sprintf("%d %s", c.PID, c.HolderStart) }

// card is the live session of exactly this agent. Its name can belong to a
// new session by now, which must get neither its messages nor its end.
func card(a teamrun.Agent) (room.Card, error) {
	c, err := cardOf(a.ID)
	if err != nil || sessionOf(c) == a.Session {
		return c, err
	}
	return room.Card{}, fmt.Errorf("%s has left; another session has its name now", a.ID)
}

func (live) Ask(a teamrun.Agent, text string) error {
	if a.Empty {
		return errors.New("its agent had already left")
	}
	c, err := card(a)
	if err != nil {
		return err
	}
	if c.CtlSock == "" {
		return errors.New("a one-shot takes no messages")
	}
	_, err = chat.SteerSystem(c.ID, "bashy", text)
	return err
}

func (live) Alive(a teamrun.Agent) bool {
	if a.PID <= 0 {
		_, err := card(a)
		return err == nil
	}
	return sameProcess(a)
}

// sameProcess: the pid still belongs to the process that was recorded.
func sameProcess(a teamrun.Agent) bool {
	if a.PID <= 0 || a.Start == "" || !room.PidAlive(a.PID) {
		return false
	}
	start, ok := room.PIDStart(a.PID)
	return ok && start == a.Start
}

func (l live) Exit(a teamrun.Agent) (string, error) {
	var err error
	before := int64(0)
	if st, err := os.Stat(a.Log); err == nil {
		before = st.Size()
	}
	switch {
	case a.Kind == "steward" && a.Foreman == "":
		wait := max(20*time.Second, min(stewardWait, time.Until(a.Until))) // never past the limit of the stop
		out, e := self(a.Cwd, "steward", "stop", "--timeout", wait.Round(time.Second).String())
		if e != nil {
			err = fmt.Errorf("%w: %s", e, strings.TrimSpace(out))
		}
	case a.Foreman != "":
		_, err = foreman.SendCommand("", a.Foreman, foreman.Command{Verb: foreman.CommandStop})
	default:
		var c room.Card
		if c, err = card(a); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			err = chat.CommandSystem(ctx, c, "exit")
			cancel()
		}
	}
	for end := time.Now().Add(exitWait); l.Alive(a) && time.Now().Before(end); {
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil || l.Alive(a) {
		return "", err // it may not have left, so nothing it printed is its farewell
	}
	return conversationIn(a.Tool, a.Log, before), nil
}

// Tools name the conversation when they leave: "claude --resume ID", "codex resume ID".
var resumeHint = regexp.MustCompile(`(?:([a-z]+)[ ]+)?(?:--resume|resume|--conversation)[ =]([0-9a-fA-F]{8}-[0-9a-fA-F-]{27})`)

// conversationIn reads what the tool printed after it was told to leave.
// Anything before that can be talk about another session.
func conversationIn(tool, log string, from int64) string {
	f, err := os.Open(log)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.NewSectionReader(f, from, 1<<20))
	if err != nil {
		return ""
	}
	id := ""
	for _, m := range resumeHint.FindAllStringSubmatch(agentpty.ScreenText(string(b)), -1) {
		if m[1] == tool {
			id = m[2]
		}
	}
	return id
}

func (live) Kill(a teamrun.Agent) error {
	if a.Foreman != "" {
		if err := foreman.Terminate("", a.Foreman, "bashy team stop"); err != nil {
			return err
		}
		return nil
	}
	if !sameProcess(a) {
		return fmt.Errorf("the program of %s is not proven to be the recorded one, so nothing was stopped", a.Name)
	}
	return killProcess(a, 5*time.Second)
}

// self runs this same bashy.
var self = func(cwd string, args ...string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if p := strings.TrimSpace(os.Getenv("BASHY_BIN")); p != "" {
		exe = p
	}
	cmd := exec.Command(exe, args...)
	if st, err := os.Stat(cwd); err == nil && st.IsDir() {
		cmd.Dir = cwd
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Ordinary interactive exits retire their own mailbox. A forced stop can
// skip that defer. Use the exact window captured before stop, never a family.
func retireStoppedMailboxes(st teamrun.State) error {
	var failures error
	for _, a := range st.Agents {
		if a.MailInstance == "" || a.Kind != "interactive" || a.State != teamrun.Killed && a.State != teamrun.Ended || a.Back != "" {
			continue
		}
		store := bus.InstanceStoreFn()
		if store == nil {
			return errors.New("cannot retire stopped mailbox without the instance store")
		}
		_, err := store.RetireIf(a.MailInstance, bus.InstanceMail, func(i fleet.Instance) error {
			if i.Label != a.ID || i.Parked != "" {
				return fmt.Errorf("window %s changed", a.ID)
			}
			cards, err := room.PeekMembers()
			if err != nil {
				return err
			}
			for _, c := range cards {
				id, _ := bus.ExplicitInstanceID(c.Principal)
				if id == i.UUID || c.ID == i.ClaimID() || c.Instance == i.UUID {
					return fmt.Errorf("window %s still has a reader", a.ID)
				}
			}
			return nil
		})
		if err != nil {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}
