// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/spf13/cobra"
)

// AssistantChatOptions configures lazy start and idle stop for the assistant
// seat's direct chat session. Start and Stop are required; nil Start or Stop is
// always an error, never a silent success.
type AssistantChatOptions struct {
	IdleTimeout time.Duration
	Start       func(ctx context.Context) error
	Stop        func(ctx context.Context) error
}

// AssistantChatLifecycle ensures concurrent first messages start the assistant
// exactly once, never stops while a turn is in flight, holds a stopping state
// until Stop finishes (so a message arriving during Stop waits and starts a new
// session that the old Stop cannot kill), and stops cleanly after idle time.
type AssistantChatLifecycle struct {
	opts     AssistantChatOptions
	mu       sync.Mutex
	running  bool
	stopping bool
	stopDone chan struct{}
	inFlight int
	closed   bool
	timer    *time.Timer
}

// NewAssistantChatLifecycle creates a lifecycle controller for the assistant seat.
func NewAssistantChatLifecycle(opts AssistantChatOptions) *AssistantChatLifecycle {
	return &AssistantChatLifecycle{opts: opts}
}

// EnsureStarted waits for any in-progress stop to finish, starts the assistant
// if not yet running, and resets the idle timer (unless a turn is in flight).
func (l *AssistantChatLifecycle) EnsureStarted(ctx context.Context) error {
	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return fmt.Errorf("assistant chat lifecycle is closed")
		}
		if l.stopping {
			done := l.stopDone
			l.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if !l.running {
			if l.opts.Start == nil {
				l.mu.Unlock()
				return fmt.Errorf("assistant chat has no Start implementation configured")
			}
			if err := l.opts.Start(ctx); err != nil {
				l.mu.Unlock()
				return err
			}
			l.running = true
		}
		if l.inFlight == 0 {
			l.resetTimerLocked()
		}
		l.mu.Unlock()
		return nil
	}
}

// BeginTurn marks an assistant answer as in flight and cancels the idle timer
// so the assistant is never stopped mid-answer.
func (l *AssistantChatLifecycle) BeginTurn() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inFlight++
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
}

// EndTurn marks one in-flight answer complete and restarts the idle timer when
// the last answer finishes.
func (l *AssistantChatLifecycle) EndTurn() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.inFlight > 0 {
		l.inFlight--
	}
	if l.inFlight == 0 && l.running && !l.stopping && !l.closed {
		l.resetTimerLocked()
	}
}

func (l *AssistantChatLifecycle) resetTimerLocked() {
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	if l.opts.IdleTimeout <= 0 {
		return
	}
	l.timer = time.AfterFunc(l.opts.IdleTimeout, func() {
		l.stopIfIdle()
	})
}

func (l *AssistantChatLifecycle) stopIfIdle() {
	l.mu.Lock()
	if !l.running || l.stopping || l.closed || l.inFlight > 0 {
		l.mu.Unlock()
		return
	}
	if l.opts.Stop == nil {
		l.mu.Unlock()
		return
	}
	l.stopping = true
	l.running = false
	l.timer = nil
	done := make(chan struct{})
	l.stopDone = done
	stop := l.opts.Stop
	l.mu.Unlock()

	_ = stop(context.Background())

	l.mu.Lock()
	l.stopping = false
	l.stopDone = nil
	close(done)
	l.mu.Unlock()
}

// Running reports whether the assistant session is currently started.
func (l *AssistantChatLifecycle) Running() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running
}

// Close cancels the idle timer and stops the assistant if running.
func (l *AssistantChatLifecycle) Close() error {
	l.mu.Lock()
	l.closed = true
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	if l.stopping {
		done := l.stopDone
		l.mu.Unlock()
		<-done
		return nil
	}
	if !l.running {
		l.mu.Unlock()
		return nil
	}
	if l.opts.Stop == nil {
		l.mu.Unlock()
		return fmt.Errorf("assistant chat has no Stop implementation configured")
	}
	l.stopping = true
	l.running = false
	done := make(chan struct{})
	l.stopDone = done
	stop := l.opts.Stop
	l.mu.Unlock()

	err := stop(context.Background())

	l.mu.Lock()
	l.stopping = false
	l.stopDone = nil
	close(done)
	l.mu.Unlock()
	return err
}

var assistantChatSubcommands = map[string]bool{
	"send":   true,
	"read":   true,
	"follow": true,
	"start":  true,
	"stop":   true,
}

// IsAssistantChatSubcommand reports whether sub is a supported `bashy meet dm
// assistant <sub>` action.
func IsAssistantChatSubcommand(sub string) bool {
	return assistantChatSubcommands[strings.ToLower(strings.TrimSpace(sub))]
}

// AssistantChatError formats a loud assistant chat error that names the next
// command an agent can run.
func AssistantChatError(cause, nextCommand string) string {
	return fmt.Sprintf("assistant chat: %s. Next: %s", strings.TrimSpace(cause), strings.TrimSpace(nextCommand))
}

// assistantSessionState is persisted under <meetdir>/assistant/state.json so
// start in one CLI process and stop/status in another see the real session.
type assistantSessionState struct {
	Running   bool      `json:"running"`
	Target    string    `json:"target,omitempty"`
	PID       int       `json:"pid,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

func assistantStatePath() (string, error) {
	base, err := baseDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "assistant", "state.json"), nil
}

func loadAssistantState() (assistantSessionState, error) {
	p, err := assistantStatePath()
	if err != nil {
		return assistantSessionState{}, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return assistantSessionState{}, nil
		}
		return assistantSessionState{}, err
	}
	var st assistantSessionState
	if err := json.Unmarshal(raw, &st); err != nil {
		return assistantSessionState{}, err
	}
	return st, nil
}

func saveAssistantState(st assistantSessionState) error {
	p, err := assistantStatePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	st.UpdatedAt = nowFn()
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o600)
}

func stopAssistantPID(pid int) error {
	if pid <= 0 {
		return nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil && !strings.Contains(err.Error(), "process already finished") {
		return err
	}
	return nil
}

// assistantStartTarget resolves the assistant seat holder using the existing
// role-DM start path (roleDMTurnTarget / ensureRoleDMTarget).
var assistantStartTarget = func(ctx context.Context, human string) (string, error) {
	st, _, err := openRoleDM("assistant", human)
	if err != nil {
		return "", err
	}
	if holder := strings.TrimSpace(st.RoleHolders["assistant"]); holder != "" {
		return canonAgent(holder), nil
	}
	return ensureRoleDMTarget(ctx, "assistant")
}

// assistantFollowPoll controls how often `dm assistant follow` polls the room
// transcript for newly appended messages.
var assistantFollowPoll = 50 * time.Millisecond

func formatTranscriptMessages(events []Event) []map[string]any {
	msgs := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		if ev.Kind != "human" && ev.Kind != "message" {
			continue
		}
		msgs = append(msgs, map[string]any{
			"speaker": ev.Speaker,
			"role":    ev.Role,
			"text":    ev.Text,
			"ts":      ev.TS,
		})
	}
	return msgs
}

func runAssistantDM(cmd *cobra.Command, args []string, jsonOut bool) error {
	if len(args) == 0 || !IsAssistantChatSubcommand(args[0]) {
		return fmt.Errorf("%s", AssistantChatError(
			"missing or unknown assistant subcommand",
			"bashy meet dm assistant <send|read|follow|start|stop> --json",
		))
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	human := humanName()
	st, _, err := openRoleDM("assistant", human)
	if err != nil {
		return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant start --json"))
	}
	writeJSONOut := func(v any) error {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(v)
	}

	switch sub {
	case "start":
		target, err := assistantStartTarget(ctx, human)
		if err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy team init --json"))
		}
		cur, _ := loadAssistantState()
		cur.Running = true
		cur.Target = target
		if err := saveAssistantState(cur); err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
		}
		if jsonOut {
			return writeJSONOut(map[string]any{"ok": true, "room": st.ID, "target": target, "running": true})
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Assistant started (%s).\n", target)
		return err

	case "stop":
		cur, err := loadAssistantState()
		if err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant start --json"))
		}
		if cur.PID > 0 {
			if err := stopAssistantPID(cur.PID); err != nil {
				return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant stop --json"))
			}
		}
		cur.Running = false
		cur.PID = 0
		if err := saveAssistantState(cur); err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant stop --json"))
		}
		if jsonOut {
			return writeJSONOut(map[string]any{"ok": true, "room": st.ID, "running": false})
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "Assistant stopped.")
		return err

	case "send":
		text := strings.TrimSpace(strings.Join(args[1:], " "))
		if text == "" {
			return fmt.Errorf("%s", AssistantChatError("message text is required", `bashy meet dm assistant send "hello" --json`))
		}
		target, err := assistantStartTarget(ctx, human)
		if err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant start --json"))
		}
		ev, err := record(st, "human", human, string(RoleHuman), text)
		if err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
		}
		res, err := invokeRelayDM(ctx, chat.Options{
			Agent:       target,
			Instruction: text,
		}, nil)
		if err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant start --json"))
		}
		replyText := strings.TrimSpace(res.Output)
		if replyText != "" {
			if _, rerr := record(st, "message", "assistant", string(RoleParticipant), replyText); rerr != nil {
				return fmt.Errorf("%s", AssistantChatError(rerr.Error(), "bashy meet dm assistant read --json"))
			}
		}
		cur, _ := loadAssistantState()
		cur.Running = true
		cur.Target = target
		_ = saveAssistantState(cur)
		if jsonOut {
			return writeJSONOut(map[string]any{
				"ok":      true,
				"room":    st.ID,
				"target":  target,
				"speaker": human,
				"text":    ev.Text,
				"reply":   replyText,
				"ts":      ev.TS,
			})
		}
		if replyText != "" {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Assistant: %s\n", replyText)
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "Sent.")
		return err

	case "read":
		events, err := readRoomTranscript(st.ID)
		if err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
		}
		msgs := formatTranscriptMessages(events)
		if jsonOut {
			return writeJSONOut(map[string]any{"ok": true, "room": st.ID, "messages": msgs})
		}
		for _, m := range msgs {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", m["speaker"], m["text"]); err != nil {
				return err
			}
		}
		return nil

	case "follow":
		seen := 0
		emitNew := func() error {
			events, err := readRoomTranscript(st.ID)
			if err != nil {
				return err
			}
			msgs := formatTranscriptMessages(events)
			for i := seen; i < len(msgs); i++ {
				if jsonOut {
					if err := writeJSONOut(msgs[i]); err != nil {
						return err
					}
				} else {
					if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", msgs[i]["speaker"], msgs[i]["text"]); err != nil {
						return err
					}
				}
			}
			seen = len(msgs)
			return nil
		}
		if err := emitNew(); err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
		}
		ticker := time.NewTicker(assistantFollowPoll)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				if err := emitNew(); err != nil {
					return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
				}
			}
		}
	}
	return nil
}
