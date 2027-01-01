package throttle

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

// A one-shot returns free text, including transcripts. Only accept a whole
// diagnostic. The broader Signals search belongs to the weave log reader.
var terminalQuotaError = regexp.MustCompile(`(?i)^` +
	`(?:(?:api error|error|request failed):\s*)?(?:(?:http )?429[ :.-]+)?` +
	`(?:(?:subscription )?quota (?:exhausted|exceeded)|(?:you've (?:hit|reached) your )?(?:usage|daily|weekly|rate) limit(?: reached| exceeded|ed)?|too many requests|insufficient_quota|resource_exhausted|rate_limit_exceeded|overloaded|http 429|429)` +
	`[.,:; -]*\s+(?:your usage window |visit https://chatgpt\.com/codex/settings/usage to purchase more credits or )?` +
	`(?:please )?(?:try again |retry |resets? )?(?:` +
	reThrottleISOReset.String() + `|` + reThrottleRetryAfter.String() + `(?: seconds?)?|` +
	reThrottleRelative.String() + `|` + reThrottleClock.String() + `|` + reThrottleDate.String() + `)[.!]?$`)

// TerminalQuota requires both failure and a future reset.
func TerminalQuota(output string, code int, now time.Time) (time.Time, bool) {
	s := strings.TrimSpace(output)
	if code == 0 || len(s) > 512 || !terminalQuotaError.MatchString(s) {
		return time.Time{}, false
	}
	if reset, ok := ParseReset(s, now); ok && reset.After(now) {
		return reset, true
	}
	return time.Time{}, false
}
