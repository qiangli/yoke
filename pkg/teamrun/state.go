// Package teamrun ends all agents of one computer in order and remembers who
// was active. It holds the record and the rules; package teamctl reaches the
// real sessions.
package teamrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

const (
	Running  = "running"  // agents may start
	Stopping = "stopping" // a stop is counting down
	Stopped  = "stopped"  // down until team start
	Paused   = "paused"   // sessions stay, nothing new starts, until team resume
)

// Ranks give the order out. A manager outlives its workers.
const (
	Worker = iota
	Manager
	Steward
	Assistant
)

func RankName(r int) string {
	return [...]string{"worker", "manager", "steward", "assistant"}[min(max(r, Worker), Assistant)]
}

// What became of an agent.
const (
	Asked  = "asked"  // told to wrap up, no answer yet
	Busy   = "busy"   // answered: needs more time
	Ready  = "ready"  // answered: wrapped up
	Ended  = "ended"  // left in order
	Killed = "killed" // ended by force at its limit
	Failed = "failed" // still there although it was ended
)

// WorkerRef identifies one independent assignment at the time of a named stop.
type WorkerRef struct {
	Sprint  int64  `json:"sprint,omitempty"`
	Name    string `json:"name"`
	ID      string `json:"id"`
	Session string `json:"session"`
	Foreman string `json:"foreman,omitempty"`
	Task    string `json:"task,omitempty"`
}

// Agent is one session that was active at the stop, with what a start
// needs to bring it back.
type Agent struct {
	GroupID      string      `json:"group_id,omitempty"`
	Workers      []WorkerRef `json:"workers,omitempty"`
	Checkpoint   bool        `json:"checkpoint,omitempty"`
	MailInstance string      `json:"mail_instance,omitempty"`
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	Rank         int         `json:"rank"`
	Kind         string      `json:"kind"` // interactive, foreman, steward, oneshot, ...
	Tool         string      `json:"tool,omitempty"`
	Binding      string      `json:"binding,omitempty"`
	Task         string      `json:"task,omitempty"`
	Cwd          string      `json:"cwd,omitempty"`
	Foreman      string      `json:"foreman,omitempty"`
	Log          string      `json:"log,omitempty"`
	PID          int         `json:"pid"`
	Session      string      `json:"session,omitempty"` // the live session itself: a name can be taken again
	Start        string      `json:"start,omitempty"`   // the process's start time: the pid alone can be another process later
	Conversation string      `json:"conversation,omitempty"`
	Note         string      `json:"note,omitempty"`
	// What the session was allowed; a start gives it back, never more.
	Began    time.Time `json:"began,omitzero"`
	Attended bool      `json:"attended,omitempty"` // the person opened it
	Unsafe   bool      `json:"unsafe,omitempty"`
	Gated    bool      `json:"gated,omitempty"`       // it asked before each action, or could only read
	Limit    string    `json:"max_runtime,omitempty"` // of a foreman session; empty: none
	Sandbox  string    `json:"sandbox,omitempty"`
	Roots    []string  `json:"writable_roots,omitempty"`
	Back     string    `json:"back,omitempty"` // what the last start did with it
	State    string    `json:"state"`
	Why      string    `json:"why,omitempty"`
	Until    time.Time `json:"until,omitzero"`
	Idle     bool      `json:"idle,omitempty"`
	Empty    bool      `json:"empty,omitempty"` // a session service whose agent had already left

	seen time.Time // last sign of life in the ledger
}

func (a Agent) Done() bool { return a.State == Ended || a.State == Killed || a.State == Failed }

// ManagerAbsence records temporary help, never ownership of a sprint.
type ManagerAbsence struct {
	Holder, Instance, Key, Recipient string
	Last, Elapsed                    time.Duration
	Notified                         bool
}
type State struct {
	LastHeal     *HealStep                `json:"last_heal,omitempty"`
	Away         map[int64]ManagerAbsence `json:"manager_absence,omitempty"`
	Pauses       map[string]PauseRequest  `json:"pauses,omitempty"`
	Groups       map[string]Group         `json:"groups,omitempty"`
	ClosingPID   int                      `json:"closing_pid,omitempty"`
	ClosingStart string                   `json:"closing_start,omitempty"`
	Closing      []string                 `json:"closing,omitempty"`
	// Named keeps the single-agent countdown independent of the launch gate.
	Named       *State    `json:"named,omitempty"`
	Target      string    `json:"target,omitempty"`
	Scoped      bool      `json:"scoped,omitempty"`
	State       string    `json:"state"`
	By          string    `json:"by,omitempty"`
	Words       string    `json:"words,omitempty"`
	Kept        string    `json:"kept,omitempty"` // the session that gave the order
	Now         bool      `json:"now,omitempty"`
	Began       time.Time `json:"began,omitzero"`
	Max         time.Time `json:"max,omitzero"`
	Finished    time.Time `json:"finished,omitzero"`
	Driver      int       `json:"driver,omitempty"` // the process that counts down
	DriverStart string    `json:"driver_start,omitempty"`
	Agents      []Agent   `json:"agents,omitempty"`
}

// Path is the record, private to this account.
func Path() (string, error) {
	home := strings.TrimSpace(os.Getenv("BASHY_HOME"))
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(h, ".bashy")
	}
	return filepath.Join(home, "team", "run.json"), nil
}

// Load answers "running" when no stop was ever ordered. An unreadable
// record is an error: guessing "running" would undo a stop.
func Load() (State, error) {
	path, err := Path()
	if err != nil {
		return State{}, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return State{State: Running}, nil
	}
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return State{}, fmt.Errorf("%w: %s: %w; repair it with: bashy team start", ErrDamaged, path, err)
	}
	return st, nil
}

// ErrDamaged: the record cannot be read, so nobody knows whether to start.
var ErrDamaged = errors.New("the team record is damaged")

// SetAside puts a damaged record away, so an ordered start is possible again.
// The running sessions are recorded apart from it.
func SetAside() error {
	if _, err := Load(); !errors.Is(err, ErrDamaged) {
		return err
	}
	path, err := Path()
	if err != nil {
		return err
	}
	return os.Rename(path, path+".damaged-"+time.Now().UTC().Format("20060102T150405Z"))
}

// Restoring lets one start at a time bring agents back.
func Restoring() (release func(), err error) {
	path, err := Path()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	l, err := lockfile.AcquireWithin(filepath.Join(filepath.Dir(path), "start.lock"), 5*time.Second, lockfile.Holder{Intent: "team start"})
	if err != nil {
		return nil, fmt.Errorf("another team order is running; look with: bashy team status: %w", err)
	}
	return func() { _ = l.Release() }, nil
}

// Update changes the record under a lock, so an answer and the countdown
// never overwrite each other.
func Update(change func(*State) error) (State, error) {
	path, err := Path()
	if err != nil {
		return State{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return State{}, err
	}
	l, err := lockfile.AcquireWithin(path+".lock", 10*time.Second, lockfile.Holder{Intent: "team stop record"})
	if err != nil {
		return State{}, err
	}
	defer func() { _ = l.Release() }()
	st, err := Load()
	if err != nil {
		return st, err
	}
	before := st.State
	if err := change(&st); err != nil {
		return st, err
	}
	if st.State != before {
		// No interval crossing a computer-wide stop or pause is chargeable.
		for id, absence := range st.Away {
			absence.Last = 0
			st.Away[id] = absence
		}
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return st, err
	}
	return st, writeWhole(path, b)
}

// writeWhole leaves the old file or the new one, never a part.
func writeWhole(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".new-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ErrDown refuses a new agent while the agents are stopped.
var ErrDown = errors.New("the agents on this computer are stopped, so none can start; open again with: bashy team start")

// ErrPaused refuses a new agent during a pause.
var ErrPaused = errors.New("the agents on this computer are paused, so none can start; go on with: bashy team resume")

// MayStart is asked by every launcher before it starts an agent.
func MayStart() error {
	st, err := Load()
	if err != nil {
		return fmt.Errorf("cannot tell whether the agents are stopped: %w; look with: bashy team status", err)
	}
	return st.canStart()
}
func (st State) canStart() error {
	switch st.State {
	case Stopping, Stopped:
		return ErrDown
	case Paused:
		return ErrPaused
	}
	return nil
}
