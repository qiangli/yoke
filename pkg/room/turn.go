package room

import (
	"fmt"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

// TurnStop describes the last unsuccessful turn. It never changes the
// process heartbeat, claim fencing or eligibility for takeover.
type TurnStop struct {
	State     string    `json:"state"`
	Reason    string    `json:"reason"`
	Since     time.Time `json:"since"`
	Reset     time.Time `json:"reset,omitzero"`
	Inferred  bool      `json:"inferred,omitempty"`
	WindowEnd time.Time `json:"window_end,omitzero"`
}

func (s *TurnStop) Active(now time.Time) bool {
	return s != nil && (s.Reset.IsZero() || s.Inferred || now.Before(s.Reset))
}
func (s *TurnStop) Blocks(now time.Time) bool {
	if !s.Active(now) {
		return false
	}
	if s.State != "limit" {
		return s.State == "terminal"
	}
	until := s.Reset
	if until.IsZero() {
		until = s.WindowEnd
	}
	return now.Before(until)
}
func (s *TurnStop) String() string {
	text := "stopped (" + s.State + "): " + s.Reason
	if s.State == "limit" {
		if s.Reset.IsZero() {
			return text + " (reset unknown)"
		}
		text += " reset " + s.Reset.UTC().Format(time.RFC3339)
		if s.Inferred {
			text += " (inferred)"
		}
	}
	return text
}

// TurnFor uses exact card identities only. A prefix can match a different launch.
func TurnFor(cards []Card, holder string, now time.Time) *TurnStop {
	if holder == "" {
		return nil
	}
	for _, c := range cards {
		if (c.ID == holder || c.ID == AgentClaimID(holder)) && c.Turn.Active(now) {
			return c.Turn
		}
	}
	return nil
}

// SetTurn shares Join's lock with resize and heartbeat publishers. Never
// recreate a departed card, or write a late result into the next launch.
func SetTurn(c Card, stop *TurnStop) error {
	return reviseCard(c, func(current *Card) { current.Turn = stop })
}

func SetAssignment(c Card, sprint int64, task string) error {
	return reviseCard(c, func(current *Card) {
		current.Todo = TaskTodo(task)
		current.Sprint, current.Task, current.AssignmentStart = sprint, task, time.Now().UTC()
	})
}

func reviseCard(c Card, change func(*Card)) error {
	dir, err := membersDir()
	if err != nil {
		return err
	}
	lock, err := lockMemberClaims(lockfile.Holder{Name: c.ID, PID: c.PID, Intent: "session turn status"}, false)
	if err != nil {
		return err
	}
	defer lock.Release()
	path := memberPath(dir, c.ID)
	current, ok := readCard(path)
	if !ok || current.PID != c.PID || current.Joined != c.Joined {
		return fmt.Errorf("session changed")
	}
	change(&current)
	return writeCardFile(path, current)
}
