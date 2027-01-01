package chat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func resumeArgs(args []string, tool, id string) ([]string, error) {
	if len(id) != 36 || uuid.Validate(id) != nil {
		return nil, errors.New("chat: invalid saved conversation ID")
	}
	switch tool {
	case "codex":
		return append(args, "resume", id), nil
	case "claude":
		return append(args, "--resume", id), nil
	default:
		return nil, fmt.Errorf("chat: %s has no verified steward restore at launch", tool)
	}
}

func (s *Session) verifyResume(ctx context.Context, tracked, want string) error {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		got, err := teamrun.ReportedConversation(tracked)
		if err != nil {
			return err
		}
		if !s.Live() {
			return errors.New("agent exited before confirmation")
		}
		if got != "" {
			if got != want {
				return errors.New("tool opened a different conversation")
			}
			if err := s.WaitIdle(ctx, 2*time.Second); err != nil {
				return err
			}
			current, err := teamrun.ReportedConversation(tracked)
			if err != nil {
				return err
			}
			if !s.Live() || current != want {
				return errors.New("session changed before the handoff")
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("no active conversation confirmed: %w", ctx.Err())
		case <-s.done:
			return errors.New("agent exited before confirmation")
		case <-tick.C:
		}
	}
}

// StewardResumeSupported is checked before starting a supervisor. ACP uses
// its own launcher, which does not yet expose a native resume operation.
func StewardResumeSupported(name, tool string) bool {
	cat := newCatalog()
	if a, ok := cat.Agent(name); ok && a.Tool != "" && a.Tool != tool {
		return false
	}
	return (tool == "codex" || tool == "claude") && !acpEnabledForAgent(cat, name)
}
