package chat

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/teamrun"
)

// mayStart is asked by every way an agent starts: a stopped or paused team
// stays so until the person opens it again.
func mayStart(agent string) error {
	if err := teamrun.MayLaunch(agent); err != nil {
		return fmt.Errorf("chat: %w", err)
	}
	st, e := teamrun.Load()
	if e != nil {
		return e
	}
	if len(st.Pauses) > 0 || len(st.Closing) > 0 {
		by, _ := bus.ProveCaller()
		if st.BlockedCaller(by.Session) {
			return st.BlockReason(by.Session)
		}
	}
	return nil
}

// trackSession records a session a person or a manager works with, so that
// team start can bring it back. A failure is told and never stops the agent.
func trackSession(c room.Card, unsafe, gated bool, sandbox string, roots []string, status io.Writer) string {
	key, err := teamrun.Track(teamrun.Agent{
		ID: c.ID, Name: cmp.Or(c.Nick, c.ID), Kind: c.Mode, Tool: c.Tool, Binding: c.Binding, Task: c.Task, Cwd: c.Cwd,
		Log: c.LogPath, PID: c.PID, Unsafe: unsafe, Gated: gated, Sandbox: sandbox, Roots: roots, Began: time.Now(), Attended: c.Mode == "interactive" && c.LaunchedBy == "",
	})
	if err != nil {
		fmt.Fprintf(status, "chat: this session cannot be brought back after a crash: %v\n", err)
	}
	return key
}

// CommandSystem types a tool's own command, such as exit or resume, for bashy
// itself (team stop and start). Like SteerSystem it is reached from inside the
// process only, after the caller's right to the whole operation was checked.
func CommandSystem(ctx context.Context, c room.Card, name string, args ...string) error {
	tool, ok := resolveCardTool(newCatalog(), c)
	if !ok {
		return fmt.Errorf("chat: the tool of session %s is not known", c.ID)
	}
	tc, ok := tool.Command(name)
	if !ok || tc.Mode != fleet.ToolCommandTUI {
		return fmt.Errorf("chat: %s has no %s command", tool.Name, name)
	}
	s := &cardCommandSession{card: c, timing: defaultCommandDeliveryTiming, system: true}
	if err := s.WaitReadyBefore(ctx); err != nil {
		return err
	}
	if err := s.SendVerbatim(fleet.RenderSlash(tc.Slash, strings.Join(args, " "))); err != nil {
		return err
	}
	return s.WaitReadyAfter(ctx)
}
