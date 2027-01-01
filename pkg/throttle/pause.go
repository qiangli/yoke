package throttle

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

// A Pause is an observed exhausted quota for one named agent. The agent key
// avoids stopping another account that happens to use the same CLI.
type Pause struct {
	Until time.Time `json:"until"`
	Cause string    `json:"cause"`
}

const agentCooldownFile = "agent_cooldowns.json"

// Status reports a still-active pause, using the caller's clock.
func Status(dir, agent string, now time.Time) (Pause, bool) {
	key := strings.ToLower(strings.TrimSpace(agent))
	c := Load(dir, agentCooldownFile)
	until, err := time.Parse(time.RFC3339, c.Tools[key])
	if err != nil || !until.After(now) {
		return Pause{}, false
	}
	return Pause{Until: until, Cause: c.Causes[key]}, true
}

// Record atomically extends an agent's pause. Concurrent one-shots cannot
// shorten a later observed reset.
func Record(dir, agent string, p Pause) error {
	if strings.TrimSpace(agent) == "" || !p.Until.After(time.Time{}) {
		return fmt.Errorf("quota pause needs agent and reset")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	l, err := lockfile.AcquireWithin(filepath.Join(dir, "agent_cooldowns.lock"), 2*time.Second,
		lockfile.Holder{Name: "agent-cooldown", PID: os.Getpid(), Intent: "record quota reset", Since: time.Now()})
	if err != nil {
		return err
	}
	defer l.Release()
	rows := Load(dir, agentCooldownFile)
	key := strings.ToLower(strings.TrimSpace(agent))
	Extend(&rows, key, p.Until, p.Cause)
	return Save(dir, agentCooldownFile, rows)
}

// TerminalQuota accepts only an unsuccessful vendor answer with an explicit
// exhausted-quota phrase and a future reset. A healthy reply or a quoted
// example in prose is not an exhausted subscription.
func TerminalQuota(output string, code int, now time.Time) (time.Time, bool) {
	if code == 0 {
		return time.Time{}, false
	}
	lines := strings.Split(output, "\n")
	for i, line := range lines {
		s := strings.TrimSpace(line)
		low := strings.ToLower(s)
		if strings.HasPrefix(low, ">") || strings.HasPrefix(low, "the user") || strings.HasPrefix(low, "user:") ||
			strings.HasPrefix(low, "for example") || strings.HasPrefix(low, "\"") || strings.HasPrefix(low, "'") ||
			strings.Contains(low, `"status":"allowed"`) || strings.Contains(low, `"status": "allowed"`) {
			continue
		}
		matched := false
		for _, signal := range Signals {
			if strings.Contains(low, signal) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		candidate := s
		if i+1 < len(lines) {
			candidate += "\n" + lines[i+1]
		}
		if reset, ok := ParseReset(candidate, now); ok && reset.After(now) {
			return reset, true
		}
	}
	return time.Time{}, false
}
