package coord

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"runtime"
	"slices"

	"github.com/qiangli/yoke/pkg/role"
)

const scriptRunEnv = "BASHY_CLAIM_SCRIPT"

type ScriptRun struct {
	Host         string `json:"host"`
	Boot         string `json:"boot"`
	PIDNamespace string `json:"pid_namespace,omitempty"`
	ID           string `json:"id"`
	PID          int    `json:"pid"`
	Start        string `json:"start"`
}

func newRun() ScriptRun {
	pid := os.Getpid()
	start, _ := processStart(pid)
	host, _ := os.Hostname()
	boot, ns := processScope()
	return ScriptRun{ID: rand.Text(), PID: pid, Start: start, Host: host, Boot: boot, PIDNamespace: ns}
}

func (r ScriptRun) state() role.Liveness {
	if r.Start == "" || r.PID <= 0 {
		return role.LivenessUnknown
	}
	host, err := os.Hostname()
	if err != nil || host == "" || host != r.Host {
		return role.LivenessUnknown
	}
	boot, ns := processScope()
	if boot == "" || boot != r.Boot || ns != r.PIDNamespace || (runtime.GOOS == "linux" && ns == "") {
		return role.LivenessUnknown
	}
	start, gone := processStart(r.PID)
	if gone || start != "" && start != r.Start {
		return role.LivenessLapsed
	}
	if start == "" {
		return role.LivenessUnknown
	}
	return role.LivenessLive
}

func inheritedRun() *ScriptRun {
	var r ScriptRun
	if json.Unmarshal([]byte(os.Getenv(scriptRunEnv)), &r) != nil || r.ID == "" || r.PID <= 0 {
		return nil
	}
	return &r
}

// Only a verified live outer shell can lend its scope to a nested script.
func BeginScript() {
	if r := inheritedRun(); r != nil && r.state() == role.LivenessLive {
		return
	}
	data, _ := json.Marshal(newRun())
	_ = os.Setenv(scriptRunEnv, string(data))
	Self() // establish a common episode for front-door git children
}

// A leftover job invoking git directly gets its own process lifetime.
func gitRun() *ScriptRun {
	r := inheritedRun()
	if r != nil && r.state() == role.LivenessLapsed {
		fresh := newRun()
		return &fresh
	}
	return r
}

func (c *Claim) scriptState() role.Liveness {
	if c.Resource != "" || c.Mode == ModeAttached || len(c.ScriptRuns) == 0 {
		return role.LivenessUnknown
	}
	state := role.LivenessLapsed
	for _, r := range c.ScriptRuns {
		switch r.state() {
		case role.LivenessLive:
			return role.LivenessLive
		case role.LivenessUnknown:
			state = role.LivenessUnknown
		}
	}
	return state
}

func surviving(runs []ScriptRun) []ScriptRun {
	return slices.DeleteFunc(slices.Clone(runs), func(r ScriptRun) bool { return r.state() == role.LivenessLapsed })
}
