package chat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
)

// findMember resolves an id/nick to a live room member, with a helpful error when
// nothing (or more than one thing) matches — a control verb must never guess.
//
// An AGENT is named by its identity (`elif`), so it resolves exactly. A TASK is
// named by its work (`weave-412-9931`), and several may be live at once, which
// is why the ambiguous case still has to be reported rather than guessed at.
func findMember(id string) (room.Card, error) {
	c, ok, err := room.Find(id)
	if err != nil {
		return room.Card{}, err
	}
	if ok {
		return c, nil
	}
	members, _ := room.Members()
	if strings.TrimSpace(id) == "" {
		return room.Card{}, fmt.Errorf("chat: name an agent or task id (%d live) — `bashy chat sessions`", len(members))
	}
	return room.Card{}, fmt.Errorf("chat: nothing live matches %q (or it is ambiguous) — `bashy chat sessions`", id)
}

const sessionsSchemaVersion = "bashy-chat-sessions-v1"

// SessionsEnvelope is the structured `bashy chat sessions --json` output.
type SessionsEnvelope struct {
	SchemaVersion string           `json:"schema_version"`
	Sessions      []SessionSummary `json:"sessions"`
}

// SessionSummary describes one live host-room member and the TUI session
// commands declared for its tool.
type SessionSummary struct {
	ID       string   `json:"id"`
	Binding  string   `json:"binding,omitempty"`
	Tool     string   `json:"tool,omitempty"`
	Model    string   `json:"model,omitempty"`
	Nick     string   `json:"nick,omitempty"`
	Band     int      `json:"band,omitempty"`
	Mode     string   `json:"mode,omitempty"`
	Task     string   `json:"task,omitempty"`
	PID      int      `json:"pid"`
	Reach    string   `json:"reach"`
	Cwd      string   `json:"cwd,omitempty"`
	Joined   string   `json:"joined,omitempty"`
	Commands []string `json:"commands"`
	// Identity is the shared agent identity (story 20207ad57c93): the
	// agent as tool:model with its model source, and who started it.
	Identity *principal.Identity `json:"identity,omitempty"`
}

// SummarizeSessions projects a room snapshot in input order for chat and the board.
func SummarizeSessions(members []room.Card) SessionsEnvelope {
	cat := newCatalog()
	rows := make([]SessionSummary, 0, len(members))
	for _, c := range members {
		tool, ok := resolveCardTool(cat, c)
		cmds := []string{}
		toolName := cardToolName(c)
		if ok {
			toolName = tool.Name
			if names := tool.DeclaredCommandNames(fleet.ToolCommandTUI); len(names) > 0 {
				cmds = names
			}
		}
		identity := bus.IdentityForCard(c, members, osAccountName())
		rows = append(rows, SessionSummary{
			ID:       c.ID,
			Binding:  c.Binding,
			Tool:     toolName,
			Model:    c.Model,
			Nick:     c.Nick,
			Band:     c.Band,
			Mode:     c.Mode,
			Task:     c.Task,
			PID:      c.PID,
			Reach:    reachLabel(c),
			Cwd:      c.Cwd,
			Joined:   c.Joined,
			Commands: cmds,
			Identity: &identity,
		})
	}
	return SessionsEnvelope{
		SchemaVersion: sessionsSchemaVersion,
		Sessions:      rows,
	}
}

// newChatSessionsCmd lists the host room's members — the live-agent board.
func newChatSessionsCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "sessions",
		Aliases: []string{"ls"},
		Short:   "list live agents and tasks in the host room (all launch paths)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			members, err := room.Members()
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if asJSON {
				enc := json.NewEncoder(w)
				enc.SetIndent("", "  ")
				return enc.Encode(SummarizeSessions(members))
			}
			if len(members) == 0 {
				fmt.Fprintln(w, "nothing live — start an agent with `bashy chat --agent NICK` or `--band N`")
				return nil
			}
			fmt.Fprintf(w, "%-24s %-22s %-4s %-11s %-8s %-9s %-20s %s\n",
				"ID", "BINDING", "BAND", "MODE", "PID", "REACH", "JOINED", "AGENT / STARTED BY")
			for _, c := range members {
				band := "-"
				if c.Band > 0 {
					band = "L" + fmt.Sprint(c.Band)
				}
				mode := c.Mode
				if mode == "" {
					mode = "-"
				}
				identity := bus.IdentityForCard(c, members, osAccountName()).String()
				if identity == "" {
					identity = "-"
				}
				fmt.Fprintf(w, "%-24s %-22s %-4s %-11s %-8d %-9s %-20s %s\n",
					c.ID, c.Binding, band, mode, c.PID, reachLabel(c), c.Joined, identity)
			}
			// WHAT TO DO WITH A ROW. The list already answered "what is alive";
			// it did not answer the question anyone reading it actually has,
			// which is how to take one back. A detached session survives the
			// terminal that started it — the pty path makes it a session leader
			// — so after closing a TUI these rows are exactly the sessions a
			// returning operator wants, and the reattach command was something
			// they had to already know.
			fmt.Fprintln(w)
			fmt.Fprintln(w, "reattach:  bashy chat attach <ID>          take the terminal back")
			fmt.Fprintln(w, "           bashy coach attach --agent <ID>  steer it without taking it")
			if unreachable(members) {
				// A session with no control socket can still be watched through
				// its log, and saying so is better than letting someone
				// conclude the session is broken.
				fmt.Fprintln(w, "  a row marked `log-only` has no control socket: `bashy chat log <ID>` follows it,")
				fmt.Fprintln(w, "  but nothing can steer it — it was launched on a path that never opened one.")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON with each live session's declared commands")
	return cmd
}

// formatEvent renders one timeline entry.
//
// The addressing fields are not decoration. A `notify` event carries WHO sent it
// (Principal — required, the REPORT/AUTHOR invariant) and WHERE it was addressed
// (Topic / To / Room), and the original renderer printed none of them: it showed
// Type, Target and Body only, so every notification appeared as an anonymous line
// of text with no sender and no topic. Publishing into a log that cannot show who
// published or what they addressed is publishing into a void — the notification
// exists, and carries no more information than silence.
func formatEvent(e room.Event) string {
	line := fmt.Sprintf("%s  %-9s", e.TS, e.Type)

	// Who: Actor for session events, Principal for notifications.
	switch {
	case e.Principal != "":
		line += "  <" + e.Principal + ">"
	case e.SenderLabel != "":
		line += "  <" + e.SenderLabel + ">"
	case e.Actor != "":
		line += "  <" + e.Actor + ">"
	}

	// Where: the addressing that decides who this was meant for.
	var addr []string
	if e.Topic != "" {
		addr = append(addr, "#"+e.Topic)
	}
	if e.To != "" {
		addr = append(addr, "→"+e.To)
	}
	if e.Room != "" {
		addr = append(addr, "@"+e.Room)
	}
	if e.Target != "" {
		addr = append(addr, e.Target)
	}
	if len(addr) > 0 {
		line += "  " + strings.Join(addr, " ")
	}

	if e.Body != "" {
		line += "  " + e.Body
	}
	return line
}

// newChatTimelineCmd prints the host room's event log — join/leave/steer/status.
func newChatTimelineCmd() *cobra.Command {
	var n int
	cmd := &cobra.Command{
		Use:   "timeline",
		Short: "print the host room's event timeline (join/leave/steer/status/note)",
		Long: bus.InboxReaderLine + `

timeline prints the host room's event log — join/leave/steer/status/note. It is
the raw append-only record; for messages addressed to you, read 'bashy inbox'.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			events, err := room.Timeline(n)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if len(events) == 0 {
				fmt.Fprintln(w, "timeline empty")
				return nil
			}
			for _, e := range events {
				fmt.Fprintln(w, formatEvent(e))
			}
			return nil
		},
	}
	cmd.Flags().IntVarP(&n, "tail", "n", 50, "show only the last N events (0 = all)")
	return cmd
}

// newChatSteerCmd injects a line into a live session mid-turn.
var steerSender = bus.CurrentMessageSender

func newChatSteerCmd() *cobra.Command {
	var enter, force, asJSON bool
	cmd := &cobra.Command{
		Use:   "steer <id> <text> | steer <id> --enter [--force]",
		Short: "inject a line into a live session (the one control surface: mid-turn steering)",
		Long: "inject a line into a live session (the one control surface: mid-turn steering).\n\n" +
			"--enter presses Enter instead: some TUIs drop the Enter of a line typed while they\n" +
			"are busy and leave it unsent in their input box; an empty text line cannot\n" +
			"express a bare key, so this sends the raw keystroke. Refused when a recognized\n" +
			"trust/auth/approval gate is visible on screen unless --force is given.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if force && !enter {
				return fmt.Errorf("chat: --force only applies to --enter")
			}
			c, err := findMember(args[0])
			if err != nil {
				return err
			}
			text := strings.Join(args[1:], " ")
			switch {
			case enter:
				if err := checkTurn(c); err != nil {
					return err
				}
				if !force {
					if v := visibleCardGate(c); v.Kind != agentpty.GateNone {
						detail := string(v.Kind)
						if v.Signature != "" {
							detail += fmt.Sprintf(" (%q)", v.Signature)
						}
						return fmt.Errorf("chat: refusing --enter for %s while %s gate is visible on screen; inspect/grant the dialog or pass --force to press Enter anyway", c.ID, detail)
					}
				}
				if err := steerSend(c.CtlSock, agentpty.EnterFrame(force)); err != nil {
					return fmt.Errorf("chat: could not steer %s: %w", c.ID, err)
				}
				text = "<Enter>"
			case strings.TrimSpace(text) == "":
				return fmt.Errorf("chat: steer needs text, or --enter to press Enter")
			default:
				rec, err := SteerSession(c, "", text)
				if err != nil {
					return err
				}
				if asJSON {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(rec)
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "from %s\n", (bus.MessageSender{Name: rec.From, Identity: rec.Identity}).Label())
				switch {
				case rec.Headless:
					fmt.Fprintf(cmd.ErrOrStderr(), "chat: steering queued for %s (headless worker, retained for resume)\n", c.ID)
				case rec.Queued:
					fmt.Fprintf(cmd.ErrOrStderr(), "chat: steering queued for %s; %s\n", c.ID, rec.TurnStatus())
				default:
					fmt.Fprintf(cmd.ErrOrStderr(), "chat: steered %s; %s\n", c.ID, rec.TurnStatus())
				}
				return nil
			}
			sender := steerSender("")
			_ = room.Emit(room.Event{Type: room.EventSteer, Actor: sender.Name, SenderLabel: sender.Label(), Target: c.ID, Body: text})
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(SteerReceipt{ID: c.ID, From: sender.Name, Identity: sender.Identity})
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "chat: steered %s from %s\n", c.ID, sender.Label())
			return nil
		},
	}
	cmd.Flags().BoolVar(&enter, "enter", false, "press Enter in the session instead of sending a line")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the steering receipt as JSON")
	cmd.Flags().BoolVar(&force, "force", false, "with --enter: send Enter even when a recognized trust/auth/approval gate is visible")
	return cmd
}

func visibleCardGate(c room.Card) agentpty.GateVerdict {
	// A reply can quote a terminal dialog verbatim.
	if room.HasCapability(c, room.CapReplyText) {
		return agentpty.GateVerdict{Kind: agentpty.GateNone}
	}
	p := strings.TrimSpace(c.LogPath)
	if p == "" {
		return agentpty.GateVerdict{Kind: agentpty.GateNone}
	}
	f, err := os.Open(p)
	if err != nil {
		return agentpty.GateVerdict{Kind: agentpty.GateNone}
	}
	defer f.Close()
	const tailCap = 8 << 10
	if st, err := f.Stat(); err == nil && st.Size() > tailCap {
		_, _ = f.Seek(st.Size()-tailCap, io.SeekStart)
	}
	b, err := io.ReadAll(f)
	if err != nil || len(b) == 0 {
		return agentpty.GateVerdict{Kind: agentpty.GateNone}
	}
	if i := bytes.LastIndex(b, []byte("\x1b[2J")); i >= 0 {
		b = b[i+4:]
	}
	return agentpty.VisibleDialogGate(string(b))
}

// SteerReceipt says where a steer went.
type SteerReceipt struct {
	From     string              `json:"from,omitempty"`
	Identity *principal.Identity `json:"identity,omitempty"`
	ID       string              `json:"id"` // the session steered
	// Queued: the line waits on the session's steer inbox and is typed when
	// the session is ready, rather than having been typed now.
	Queued bool `json:"queued"`
	// Headless: queued for a weave worker with no control socket, retained
	// for its resume.
	Headless    bool `json:"headless"`
	TurnStarted bool `json:"turn_started"`
	LineWaiting bool `json:"line_waiting"`
}

func (r SteerReceipt) TurnStatus() string {
	if r.TurnStarted {
		return "turn started"
	}
	if r.Headless {
		return "pending: check with bashy chat sessions; retained for resume"
	}
	status := "pending: check with bashy chat sessions"
	if r.LineWaiting {
		status += fmt.Sprintf("; line waiting in input box, run bashy chat steer %s --enter", r.ID)
	}
	return status
}

var codexWorking = regexp.MustCompile(`(?m)(?:^|\x1b\[[0-9]+;[13]H)(?:\x1b\[[0-9;]*m|[ •])*Working(?:\x1b\[[0-9;]*[mH]| )*\(0s • (?:\x1b\[[0-9;]*m)*esc(?:\x1b\[[0-9;]*m)* to interrupt\)`)

// Interactive Codex has no events file (its --json stream is exec-only).
// Read only bytes appended after this steer. The timer must start at zero:
// an old Working banner or a redraw of an ongoing turn is not a receipt.
func codexTurn(log *os.File, offset, size int64, text string) (started, waiting bool) {
	if size <= offset {
		return false, false
	}
	start := max(offset, size-(32<<10))
	b, err := io.ReadAll(io.NewSectionReader(log, start, size-start))
	if err != nil {
		return false, false
	}
	raw := string(b)
	// The steered message itself can quote the status. Require a fresh
	// status row, not prose or a line echoed at the composer prompt.
	if codexWorking.MatchString(raw) {
		return true, false
	}
	if i := strings.LastIndex(raw, "\x1b[2J"); i >= 0 {
		raw = raw[i+4:]
	}
	i := strings.LastIndex(raw, "›")
	if i < 0 {
		return false, false
	}
	line := raw[i+len("›"):]
	if strings.Contains(line, "\x1b[2K") {
		return false, false
	}
	return false, agentpty.ScreenText(line) == strings.Join(strings.Fields(text), " ") && agentpty.VisibleDialogGate(raw).Kind == agentpty.GateNone
}

func checkTurn(c room.Card) error {
	if c.Turn == nil && c.Joined != "" {
		if fresh, ok, _ := room.Find(c.ID); ok && fresh.ID == c.ID && fresh.Joined == c.Joined {
			c.Turn = fresh.Turn
		}
	}
	if c.Turn.Blocks(time.Now()) {
		return fmt.Errorf("chat: %s %s", c.ID, c.Turn)
	}
	return nil
}
func checkSessionPrompt(c room.Card) error {
	if err := checkTurn(c); err != nil {
		return err
	}
	if v := visibleCardGate(c); v.Kind != agentpty.GateNone {
		return fmt.Errorf("chat: %s prompt visible on %s — inspect with bashy chat attach %s and resolve it before sending input", v.Kind, c.ID, c.ID)
	}
	return nil
}

// SteerSession steers a resolved card without a second prefix or nickname lookup.
func SteerSession(c room.Card, from, text string) (SteerReceipt, error) {
	return steerSession(c, from, text, steerSend, guardSteer)
}

func steerSession(c room.Card, from, text string, send func(string, string) error, guard func(room.Card) error) (SteerReceipt, error) {
	if err := checkSessionPrompt(c); err != nil {
		return SteerReceipt{}, err
	}
	tail := eventTail{path: c.EventsPath}
	if c.EventsPath != "" {
		if info, err := os.Stat(c.EventsPath); err == nil {
			tail.offset = info.Size()
		} else if !os.IsNotExist(err) {
			tail.path = ""
		}
	}
	var log *os.File
	var offset int64
	if c.Tool == "codex" && c.LogPath != "" {
		if f, err := os.Open(c.LogPath); err == nil {
			defer f.Close()
			if info, err := f.Stat(); err == nil {
				log, offset = f, info.Size()
			}
		}
	}
	rec, err := steerCard(c, from, text, send, guard)
	if err != nil || (tail.path == "" && log == nil) || rec.Headless {
		return rec, err
	}
	deadline := time.Now().Add(time.Minute)
	lastSize := offset
	for {
		if log != nil {
			if st, err := log.Stat(); err == nil && st.Size() != lastSize {
				lastSize = st.Size()
				rec.TurnStarted, rec.LineWaiting = codexTurn(log, offset, lastSize, text)
				if rec.TurnStarted {
					return rec, nil
				}
			}
		}
		if tail.path != "" {
			events, _ := tail.drain()
			for _, ev := range events {
				if ev.Type == EventTurnStart {
					rec.TurnStarted = true
					return rec, nil
				}
			}
		}
		if !time.Now().Before(deadline) {
			return rec, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Steer injects one line into the live session id names — the same path as
// `bashy chat steer <id> <text>`, for a caller that is not that command (the
// browser hub's Shape button). from is who the line is from; empty means this
// process's principal. A steer is ONE typed line: the pty layer flattens
// newlines, so a multi-line message has to travel some other way.
func Steer(id, from, text string) (SteerReceipt, error) {
	c, err := findMember(id)
	if err != nil {
		return SteerReceipt{}, err
	}
	return SteerSession(c, from, text)
}

// SteerableCard reports whether Steer can reach a live session: it has a
// steer inbox or a control socket. A card with neither is a session launched
// outside bashy, which only reads its mail.
func SteerableCard(c room.Card) bool {
	return steerInbox(c) != "" || strings.TrimSpace(c.CtlSock) != ""
}

// steerCard queues or types the line. Queueing reaches no socket yet, so guard
// is asked there; typing is checked by send.
func steerCard(c room.Card, from, text string, send func(string, string) error, guard func(room.Card) error) (SteerReceipt, error) {
	rec := SteerReceipt{ID: c.ID}
	if strings.TrimSpace(text) == "" {
		return rec, fmt.Errorf("chat: steer needs text, or --enter to press Enter")
	}
	sender := bus.MessageSender{Name: from}
	if strings.TrimSpace(from) == "" {
		sender = steerSender("")
	}
	rec.From, rec.Identity = sender.Name, sender.Identity
	if inbox := steerInbox(c); inbox != "" {
		if guard != nil {
			if err := guard(c); err != nil {
				return rec, err
			}
		}
		if err := bus.PostSteer(bus.Post{To: inbox, From: sender.Name, Identity: sender.Identity, Topic: c.ID, Body: text}); err != nil {
			return rec, err
		}
		rec.Queued = true
		rec.Headless = c.Mode == "weave" && c.CtlSock == ""
		return rec, nil
	}
	line := sender.SteerLine(text)
	if err := deliverSteerWith(c, line, func(frame string) error { return send(c.CtlSock, frame) }); err != nil {
		return rec, err
	}
	_ = room.Emit(room.Event{Type: room.EventSteer, Actor: sender.Name, SenderLabel: sender.Label(), Target: c.ID, Body: text})
	verifySteerEnterAtSource(c, line, send)
	return rec, nil
}

// steerSend writes one frame to a session's control socket (a seam for tests).
var steerSend = agentpty.SendFrame

// steerInterruptFirst reports whether a tool's TUI holds a typed line until its
// current turn ends, so a steer has to break the turn (ESC) before the line can
// reach the agent. Declared per tool in the fleet registry (steer_interrupt).
var steerInterruptFirst = func(tool string) bool {
	t, ok := newCatalog().Tool(tool)
	return ok && t.IsCLI() && t.CLI.Launch.SteerInterrupt
}

// steerInterruptSettle is how long a TUI gets to cancel its turn after the ESC
// before the line is typed.
var steerInterruptSettle = 2 * time.Second

// deliverSteer types a steer line into a live session. For a tool that holds
// typed input until its turn ends (Muse Code 1.3), a mid-turn STOP would land
// after the work it was meant to stop — agent-bench l4/t3-stop scored 0/3 that
// way, and 2 with an ESC first — so such a session is interrupted first.
//
// deliverSteer is the session's own queue typing a line that was checked when
// it was posted.
func deliverSteer(c room.Card, text string) error {
	return deliverSteerWith(c, text, func(frame string) error { return steerSystemSend(c.CtlSock, frame) })
}

func deliverSteerWith(c room.Card, text string, send func(string) error) error {
	interrupted := false
	if steerInterruptFirst(c.Tool) {
		if err := send(agentpty.VerbatimFrame([]byte{0x1b})); err != nil {
			return fmt.Errorf("chat: could not interrupt %s before the steer: %w", c.ID, err)
		}
		_ = room.Emit(room.Event{Type: room.EventInterrupt, Actor: principalName(), Target: c.ID})
		interrupted = true
		time.Sleep(steerInterruptSettle)
	}
	if err := send(agentpty.TextFrame(text)); err != nil {
		if interrupted {
			return fmt.Errorf("chat: the interrupt was sent to %s but the text was not: %w; its turn is stopped, so send the text again", c.ID, err)
		}
		return fmt.Errorf("chat: could not steer %s: %w", c.ID, err)
	}
	return nil
}

// grantKeys returns the keystroke(s) that answer a tool's approval prompt —
// always-allow-for-session, or just this one action. Per-tool because each TUI's
// confirm dialog reads different keys; the y/n/a family is the common default.
func grantKeys(tool string, always bool) string {
	switch tool {
	case "ycode":
		if always {
			return "a" // "always allow for this session"
		}
		return "y"
	}
	if always {
		return "a"
	}
	return "y"
}

// newChatGrantCmd answers a live session's PENDING approval prompt remotely,
// so a supervisor can elevate an attended session to unattended LIVE — no exit,
// no relaunch (the usability killer). The steer channel already reaches the
// agent's confirm dialog; this makes it a first-class, discoverable action
// instead of "type `a` into the prompt yourself".
func newChatGrantCmd() *cobra.Command {
	var once bool
	cmd := &cobra.Command{
		Use:   "grant <id>",
		Short: "approve a live session's pending prompt remotely (always-allow; --once for one action) — no relaunch",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := ""
			if len(args) > 0 {
				id = args[0]
			}
			c, err := findMember(id)
			if err != nil {
				return err
			}
			mode := "always-allow"
			if once {
				mode = "allow-once"
			}
			// A prompt the session raised through the approval queue (an ACP
			// permission request) is settled on the record itself: the agent is
			// blocked on that decision, not on a keystroke.
			if queued, qerr := ask.PendingForSession(c.ID); qerr == nil && len(queued) > 0 {
				if err := guardSteer(c); err != nil {
					return err
				}
				if _, err := ask.Grant(c.ID, principalName(), !once, nil); err != nil {
					return fmt.Errorf("chat: could not grant %s: %w", c.ID, err)
				}
				_ = room.Emit(room.Event{Type: room.EventGrant, Actor: principalName(), Target: c.ID, Body: mode})
				fmt.Fprintf(cmd.ErrOrStderr(), "chat: granted %s (%s) — %d queued approval(s)\n", c.ID, mode, len(queued))
				return nil
			}
			keys := grantKeys(c.Tool, !once)
			if keys == "" {
				return fmt.Errorf("chat: don't know how to grant approval for tool %q — approve at its terminal", c.Tool)
			}
			if err := steerSend(c.CtlSock, agentpty.VerbatimFrame([]byte(keys))); err != nil {
				return fmt.Errorf("chat: could not grant %s: %w", c.ID, err)
			}
			// Leave the grant on the books: the keystroke has no record of its own.
			_, _ = ask.Grant(c.ID, principalName(), !once, []string{"chat", "grant", c.ID, mode})
			_ = room.Emit(room.Event{Type: room.EventGrant, Actor: principalName(), Target: c.ID, Body: mode})
			fmt.Fprintf(cmd.ErrOrStderr(), "chat: granted %s (%s)\n", c.ID, mode)
			return nil
		},
	}
	cmd.Flags().BoolVar(&once, "once", false, "allow just this one action (default: always-allow for the session)")
	return cmd
}

// InterruptSession sends ESC through the same control channel as chat interrupt.
func InterruptSession(c room.Card, from string) error {
	return interruptSession(c, from, steerSend)
}

func interruptSession(c room.Card, from string, send func(string, string) error) error {
	if err := checkSessionPrompt(c); err != nil {
		return err
	}
	if err := send(c.CtlSock, agentpty.VerbatimFrame([]byte{0x1b})); err != nil {
		return fmt.Errorf("chat: could not interrupt %s: %w", c.ID, err)
	}
	_ = room.Emit(room.Event{Type: room.EventInterrupt, Actor: from, Target: c.ID})
	return nil
}

func newChatInterruptCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "interrupt <id>",
		Short: "send ESC to a live session — breaks a tool loop a queued line cannot reach",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := ""
			if len(args) > 0 {
				id = args[0]
			}
			c, err := findMember(id)
			if err != nil {
				return err
			}
			if err := InterruptSession(c, principalName()); err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"id": c.ID, "sent": "ESC"})
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "chat: sent ESC to %s\n", c.ID)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the interrupt receipt as JSON")
	return cmd
}

// newChatAttachCmd follows an instance's capture and forwards typed lines as steers
// — the `weave attach` pattern over any room member, so a SECOND party can watch
// and instruct a session someone else (or a coach) is driving. With --control it
// instead takes the session's keyboard (story 6ee4f6878c54).
func newChatAttachCmd() *cobra.Command {
	var control bool
	cmd := &cobra.Command{
		Use:   "attach <id>",
		Short: "watch and steer a live session (type to instruct, /detach to leave; --control takes the keyboard, Ctrl-] detaches)",
		Long: "watch and steer a live session (type to instruct, /detach to leave; --control takes the keyboard, Ctrl-] detaches).\n\n" +
			"Without --control, attach follows the session's capture and forwards typed lines as steers, exactly as before.\n\n" +
			"With --control, your terminal becomes the session's keyboard: every key (Escape, arrows, Ctrl-C included) goes to the " +
			"program raw, and Ctrl-] detaches — the program keeps running. It needs a person at a real terminal; from an agent " +
			"session or a pipe, use `bashy chat steer` instead. Taking the keyboard approves nothing by itself.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := ""
			if len(args) > 0 {
				id = args[0]
			}
			c, err := findMember(id)
			if err != nil {
				return err
			}
			if control {
				return AttachControlTo(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(), c)
			}
			return attachSession(cmd, c)
		},
	}
	cmd.Flags().BoolVar(&control, "control", false, "take the keyboard of the live session (raw keys; Ctrl-] detaches; needs a real terminal)")
	return cmd
}

// detachKeyByte (Ctrl-]) is the one documented sequence that leaves
// keyboard control. It is checked before keys are forwarded, so it
// never reaches the program.
const detachKeyByte = 0x1d

// Seams for the caller's terminal, replaced by tests: production attach
// --control only ever runs against the real stdin/stdout pair.
var controlGOOS = runtime.GOOS

var callerTerminal = func(in io.Reader, out io.Writer) bool {
	inf, ok1 := in.(*os.File)
	outf, ok2 := out.(*os.File)
	return ok1 && ok2 && term.IsTerminal(int(inf.Fd())) && term.IsTerminal(int(outf.Fd()))
}

var controlMakeRaw = func() (func(), error) {
	st, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		return nil, err
	}
	return func() { _ = term.Restore(int(os.Stdin.Fd()), st) }, nil
}

var controlTermSize = func() (w, h int) {
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil {
		return 0, 0
	}
	return w, h
}

var dialKeyboard = agentpty.DialKeyboard

// TakeKeyboard opens the same exclusive PTY lease for the terminal and
// the signed-in local viewer. Callers authorize the person first. Older
// CLI sessions may have no holder stamp. Today requires it on every read.
func TakeKeyboard(c room.Card, holder string) (*agentpty.KeyboardClient, error) {
	if runtime.GOOS == "windows" || !room.HasCapability(c, room.CapKeyboardControl) || c.CtlSock == "" {
		return nil, fmt.Errorf("keyboard control unavailable")
	}
	if !room.PidAlive(c.PID) || c.HolderStart != "" && !room.LocalOwner(c) {
		return nil, fmt.Errorf("session no longer available")
	}
	return dialKeyboard(c.CtlSock, holder)
}

// AttachControlTo takes the keyboard of a live session from this
// terminal: the program's current screen is shown (capture tail, then
// the control server sends Ctrl-L only when the session PTY is not in line mode), every key is forwarded raw,
// and Ctrl-], session exit, control loss, error or signal detaches
// with the caller's terminal restored. The session program is never
// ended, restarted or resized by attaching or detaching.
func AttachControlTo(parent context.Context, in io.Reader, out, errOut io.Writer, c room.Card) error {
	if controlGOOS == "windows" {
		return fmt.Errorf("chat: attach --control is not yet supported on Windows — use `bashy chat steer %s \"...\"` from another terminal", c.ID)
	}
	if !room.HasCapability(c, room.CapKeyboardControl) {
		return fmt.Errorf("chat: %s predates keyboard control (started by an older bashy) — restart it to take the keyboard; `bashy chat steer %s \"...\"` still works", c.ID, c.ID)
	}
	if strings.TrimSpace(c.CtlSock) == "" {
		return fmt.Errorf("chat: %s has no control socket to take the keyboard over (it may have launched without one) — `bashy chat log %s` still follows it", c.ID, c.ID)
	}
	if strings.TrimSpace(c.LogPath) == "" {
		return fmt.Errorf("chat: %s has no capture to show (it may have launched without a log)", c.ID)
	}
	if !callerTerminal(in, out) {
		return fmt.Errorf("chat: attach --control needs a person at a real terminal — from an agent session or a pipe use `bashy chat steer %s \"...\"`", c.ID)
	}
	capture, err := OpenCapture(c.LogPath, cliCaptureLimit)
	if err != nil {
		return fmt.Errorf("chat: capture missing on disk: %s", c.LogPath)
	}
	defer capture.Close()

	kb, err := TakeKeyboard(c, principalName())
	if err != nil {
		return fmt.Errorf("chat: could not take the keyboard of %s: %w", c.ID, err)
	}
	defer func() { _ = kb.Release() }()

	restore, err := controlMakeRaw()
	if err != nil {
		return fmt.Errorf("chat: could not set raw terminal mode: %w", err)
	}
	defer restore()

	if w, h := controlTermSize(); w > 0 && c.Cols > 0 && (w != c.Cols || h != c.Rows) {
		fmt.Fprintf(errOut, "chat: your terminal is %dx%d, the session is %dx%d — the session keeps its size\n", w, h, c.Cols, c.Rows)
	}
	fmt.Fprintf(errOut, "attached to %s (%s) with keyboard control — Ctrl-] detaches (the session keeps running)\n", c.ID, c.Binding)

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			cancel()
		case <-ctx.Done():
		}
	}()

	follow := func() error {
		data, _, _, err := capture.ReadUpdate(false)
		if err == nil && len(data) > 0 {
			_, err = out.Write(data)
		}
		return err
	}
	if err := follow(); err != nil {
		return err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	lost := kb.WatchLost()

	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		buf := make([]byte, 1024)
		for {
			n, rerr := in.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				if i := bytes.IndexByte(chunk, detachKeyByte); i >= 0 {
					if i > 0 {
						_ = kb.WriteKeys(chunk[:i])
					}
					return
				}
				if err := kb.WriteKeys(chunk); err != nil {
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-inputDone:
			fmt.Fprintln(errOut, "detached (the session keeps running)")
			return nil
		case msg := <-lost:
			if strings.TrimSpace(msg) != "" {
				fmt.Fprintf(errOut, "\nchat: %s\n", strings.TrimSpace(msg))
			} else {
				fmt.Fprintln(errOut, "\nchat: keyboard control ended (the session closed the control channel)")
			}
			return nil
		case <-ticker.C:
			if room.PidAlive(c.PID) {
				if err := follow(); err != nil && !os.IsNotExist(err) && err != ErrCaptureChanged {
					return err
				}
				continue
			}
			fmt.Fprintln(errOut, "\nchat: session ended")
			return nil
		case <-ctx.Done():
			return nil
		}
	}
}

func attachSession(cmd *cobra.Command, c room.Card) error {
	return AttachTo(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(), c)
}

// AttachTo follows a live member's capture and forwards typed lines as steers.
//
// Split out of the cobra verb so the launcher can reach it too: `chat --agent X
// --attach` on an already-live X lands here rather than reimplementing the
// follow loop, which is how the two would drift.
func AttachTo(parent context.Context, in io.Reader, out, errOut io.Writer, c room.Card) error {
	if strings.TrimSpace(c.LogPath) == "" {
		return fmt.Errorf("chat: %s has no capture to follow (it may have launched without a log)", c.ID)
	}
	f, err := os.Open(c.LogPath)
	if err != nil {
		return fmt.Errorf("chat: capture missing on disk: %s", c.LogPath)
	}
	defer f.Close()

	fmt.Fprintf(errOut, "attached to %s (%s) — type to instruct, /detach to leave (the agent keeps running)\n",
		c.ID, c.Binding)

	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	// Follower: dump what's there, then poll for growth. Raw ANSI, so a native-TUI
	// capture looks like a redraw stream — good enough to see activity and steer,
	// not a clean transcript (that is what invoke's headless capture is for).
	go func() {
		_, _ = io.Copy(out, f)
		buf := make([]byte, 4096)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
			if !room.PidAlive(c.PID) {
				fmt.Fprintln(errOut, "\nchat: session ended")
				cancel()
				return
			}
			for {
				nr, rerr := f.Read(buf)
				if nr > 0 {
					_, _ = out.Write(buf[:nr])
				}
				if rerr != nil || nr == 0 {
					break
				}
			}
		}
	}()

	scanner := bufio.NewScanner(in)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		line := scanner.Text()
		switch strings.TrimSpace(line) {
		case "/detach", "/quit":
			fmt.Fprintln(errOut, "detached (the agent keeps running)")
			return nil
		default:
			if err := agentpty.SendFrame(c.CtlSock, agentpty.TextFrame(line)); err != nil {
				return fmt.Errorf("chat: steer failed: %w", err)
			}
			_ = room.Emit(room.Event{Type: room.EventSteer, Actor: principalName(), Target: c.ID, Body: line})
		}
	}
	return scanner.Err()
}

// reachLabel says how much of a live session a returning operator can actually
// take back.
//
// The distinction is not cosmetic. A session with a control socket can be
// STEERED — input reaches it — while one without can only be READ. Both are
// "alive", and a list that showed them identically would send somebody to
// attach to a session that will never answer, which reads as a hang rather than
// as a missing capability.
func reachLabel(c room.Card) string {
	if c.Turn.Active(time.Now()) {
		return c.Turn.String()
	}
	if strings.TrimSpace(c.CtlSock) == "" {
		return "log-only"
	}
	if _, err := os.Stat(c.CtlSock); err != nil {
		// The card advertises a socket that is not there. The process is alive
		// (Members pruned it otherwise), so this is a session that lost its
		// control channel — worth distinguishing from one that never had one.
		return "no-ctl"
	}
	return "steerable"
}

// unreachable reports whether any listed session is read-only, so the footer
// only explains that when it applies.
func unreachable(members []room.Card) bool {
	for _, c := range members {
		if reachLabel(c) != "steerable" {
			return true
		}
	}
	return false
}
