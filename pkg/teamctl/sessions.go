// Package teamctl is `bashy team stop|start|restart|pause|resume|status|ready`:
// the rules of package teamrun applied to the real sessions of this computer.
package teamctl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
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
		a := teamrun.Agent{ID: c.ID, Name: c.Nick, Kind: c.Mode, Tool: c.Tool, Binding: c.Binding, Task: c.Task, Cwd: c.Cwd, Log: c.LogPath, PID: c.PID, Start: c.HolderStart}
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
			} else if c.Mode == "oneshot" {
				a.PID, a.Start = 0, "" // no agent program recorded: nothing here may be killed
			}
		}
		for _, t := range tracked {
			if t.ID == c.ID && (t.PID == c.PID) {
				a.Conversation, a.Unsafe, a.Sandbox, a.Roots = t.Conversation, t.Unsafe, t.Sandbox, t.Roots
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

func card(id string) (room.Card, error) {
	cards, err := room.PeekMembers()
	if err != nil {
		return room.Card{}, err
	}
	if i := slices.IndexFunc(cards, func(c room.Card) bool { return c.ID == id }); i >= 0 {
		return cards[i], nil
	}
	return room.Card{}, fmt.Errorf("%s has left", id)
}

func (live) Ask(a teamrun.Agent, text string) error {
	if a.Empty {
		return errors.New("its agent had already left")
	}
	c, err := card(a.ID)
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
		_, err := card(a.ID)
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
	switch {
	case a.Kind == "steward" && a.Foreman == "":
		out, e := self(a.Cwd, "steward", "stop", "--timeout", stewardWait.String())
		if e != nil {
			err = fmt.Errorf("%w: %s", e, strings.TrimSpace(out))
		}
	case a.Foreman != "":
		_, err = foreman.SendCommand("", a.Foreman, foreman.Command{Verb: foreman.CommandStop})
	default:
		var c room.Card
		if c, err = card(a.ID); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			err = chat.CommandSystem(ctx, c, "exit")
			cancel()
		}
	}
	for end := time.Now().Add(exitWait); l.Alive(a) && time.Now().Before(end); {
		time.Sleep(200 * time.Millisecond)
	}
	return conversationIn(a.Log), err
}

// Tools name the conversation when they leave: "claude --resume ID", "codex resume ID".
var resumeHint = regexp.MustCompile(`(?:--resume|resume|--conversation)[ =]([0-9a-fA-F]{8}-[0-9a-fA-F-]{27})`)

func conversationIn(log string) string {
	tail, err := agentpty.ReadWaitTail(log)
	if err != nil {
		return ""
	}
	if all := resumeHint.FindAllStringSubmatch(tail, -1); len(all) > 0 {
		return all[len(all)-1][1]
	}
	return ""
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
