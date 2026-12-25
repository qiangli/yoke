// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
)

// AssistantChatOptions configures lazy start and idle stop for the assistant
// seat's direct chat session.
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
			if l.opts.Start != nil {
				if err := l.opts.Start(ctx); err != nil {
					l.mu.Unlock()
					return err
				}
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
	l.stopping = true
	l.running = false
	l.timer = nil
	done := make(chan struct{})
	l.stopDone = done
	stop := l.opts.Stop
	l.mu.Unlock()

	if stop != nil {
		_ = stop(context.Background())
	}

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
	l.stopping = true
	l.running = false
	done := make(chan struct{})
	l.stopDone = done
	stop := l.opts.Stop
	l.mu.Unlock()

	var err error
	if stop != nil {
		err = stop(context.Background())
	}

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

// assistantChatController is the process-level lifecycle seam for the
// assistant seat's DM room. Tests may replace it.
var assistantChatController = NewAssistantChatLifecycle(AssistantChatOptions{
	IdleTimeout: 10 * time.Minute,
})

func runAssistantDM(cmd *cobra.Command, args []string, jsonOut bool) error {
	if len(args) == 0 || !IsAssistantChatSubcommand(args[0]) {
		return fmt.Errorf("%s", AssistantChatError(
			"missing or unknown assistant subcommand",
			"bashy meet dm assistant <send|read|follow|start|stop> --json",
		))
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	human := humanName()
	st, _, err := openRoleDM("assistant", human)
	if err != nil {
		return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant start --json"))
	}
	writeOut := func(v any, plain string) error {
		if jsonOut {
			enc := json.NewEncoder(cmd.OutOrStdout())
			return enc.Encode(v)
		}
		_, err := fmt.Fprintln(cmd.OutOrStdout(), plain)
		return err
	}

	switch sub {
	case "start":
		if err := assistantChatController.EnsureStarted(cmd.Context()); err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant start --json"))
		}
		return writeOut(map[string]any{"ok": true, "room": st.ID, "running": assistantChatController.Running()}, "Assistant started.")
	case "stop":
		if err := assistantChatController.Close(); err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant stop --json"))
		}
		return writeOut(map[string]any{"ok": true, "room": st.ID, "running": false}, "Assistant stopped.")
	case "send":
		text := strings.TrimSpace(strings.Join(args[1:], " "))
		if text == "" {
			return fmt.Errorf("%s", AssistantChatError("message text is required", `bashy meet dm assistant send "hello" --json`))
		}
		if err := assistantChatController.EnsureStarted(cmd.Context()); err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant start --json"))
		}
		ev, err := record(st, "human", human, string(RoleHuman), text)
		if err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
		}
		return writeOut(map[string]any{"ok": true, "room": st.ID, "speaker": human, "text": ev.Text, "ts": ev.TS}, "Sent.")
	case "read", "follow":
		events, err := readRoomTranscript(st.ID)
		if err != nil {
			return fmt.Errorf("%s", AssistantChatError(err.Error(), "bashy meet dm assistant read --json"))
		}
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
		return writeOut(map[string]any{"ok": true, "room": st.ID, "messages": msgs}, fmt.Sprintf("%d message(s).", len(msgs)))
	}
	return nil
}
