// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// AssistantChatOptions configures lazy start and idle stop for the assistant
// seat's direct chat session.
type AssistantChatOptions struct {
	IdleTimeout time.Duration
	Start       func(ctx context.Context) error
	Stop        func(ctx context.Context) error
}

// AssistantChatLifecycle ensures concurrent first messages start the assistant
// exactly once and idle time stops it cleanly, leaving no process behind.
type AssistantChatLifecycle struct {
	opts    AssistantChatOptions
	mu      sync.Mutex
	running bool
	closed  bool
	timer   *time.Timer
}

// NewAssistantChatLifecycle creates a lifecycle controller for the assistant seat.
func NewAssistantChatLifecycle(opts AssistantChatOptions) *AssistantChatLifecycle {
	return &AssistantChatLifecycle{opts: opts}
}

// EnsureStarted starts the assistant if it is not yet running and resets its
// idle timer. Concurrent calls serialize on the mutex so Start runs once.
func (l *AssistantChatLifecycle) EnsureStarted(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return fmt.Errorf("assistant chat lifecycle is closed")
	}
	if !l.running {
		if l.opts.Start != nil {
			if err := l.opts.Start(ctx); err != nil {
				return err
			}
		}
		l.running = true
	}
	l.resetTimerLocked()
	return nil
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
		l.mu.Lock()
		if !l.running || l.closed {
			l.mu.Unlock()
			return
		}
		l.running = false
		l.timer = nil
		stop := l.opts.Stop
		l.mu.Unlock()
		if stop != nil {
			_ = stop(context.Background())
		}
	})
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
	wasRunning := l.running
	l.running = false
	stop := l.opts.Stop
	l.mu.Unlock()
	if wasRunning && stop != nil {
		return stop(context.Background())
	}
	return nil
}

// AssistantMessage is one message in the seat's durable history.
type AssistantMessage struct {
	Speaker string    `json:"speaker"`
	Text    string    `json:"text"`
	TS      time.Time `json:"ts"`
}

// AssistantSeatHistory stores direct-chat messages keyed to the assistant seat
// so history survives changes to the underlying tool or model.
type AssistantSeatHistory struct {
	mu       sync.Mutex
	human    string
	model    string
	messages []AssistantMessage
}

// NewAssistantSeatHistory creates a seat-keyed history for human.
func NewAssistantSeatHistory(human string) *AssistantSeatHistory {
	return &AssistantSeatHistory{human: human}
}

// Append records a message on the seat's history.
func (h *AssistantSeatHistory) Append(speaker, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.messages = append(h.messages, AssistantMessage{
		Speaker: speaker,
		Text:    text,
		TS:      nowFn(),
	})
}

// SetModel updates the member's backing tool:model for subsequent sessions
// without clearing any prior messages.
func (h *AssistantSeatHistory) SetModel(model string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.model = strings.TrimSpace(model)
}

// CurrentModel returns the active tool:model for the next message.
func (h *AssistantSeatHistory) CurrentModel() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.model
}

// Messages returns a copy of the seat's durable history.
func (h *AssistantSeatHistory) Messages() []AssistantMessage {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]AssistantMessage, len(h.messages))
	copy(out, h.messages)
	return out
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
