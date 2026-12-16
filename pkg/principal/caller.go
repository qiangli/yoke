package principal

import (
	"os"
	"strings"
	"sync/atomic"

	"github.com/qiangli/yoke/pkg/fleet"
)

// CallerIdentity is who the current process acts as, resolved ONE way for every
// decision path (Sprint 791): the approvals queue (pkg/ask) and the chain of
// command (pkg/team) must never disagree about whether a caller is an agent or a
// person, or which agent it is.
type CallerIdentity struct {
	// Agent is the agent name, empty when no name is known.
	Agent string
	// Instance is the agent instance UUID, empty when none.
	Instance string
	// Person is the person name; set only when nothing marks the process as
	// an agent.
	Person string
}

// IsAgent reports whether any agent signal was present.
func (c CallerIdentity) IsAgent() bool { return c.Agent != "" || c.Instance != "" }

// DetectAgentTool reports a detected agent harness; a var for tests.
var DetectAgentTool = fleet.DetectTool

// RecordHarness prevents a launched member or an attended assistant
// from becoming a person for approvals by dropping its environment.
var recordedHarness atomic.Pointer[string]

func RecordHarness(name string) {
	if name == "" {
		recordedHarness.Store(nil)
		return
	}
	recordedHarness.Store(&name)
}

// ResolveCaller resolves the current process's identity with one precedence:
// any agent signal makes the caller an agent — the instance (an agent URN
// naming a UUID, else BASHY_INSTANCE), and the name from the first of
// BASHY_AGENT, BASHY_AGENT_ID, WEAVE_AGENT, an agent BASHY_PRINCIPAL, a detected
// harness. Only with no agent signal at all is the caller the person named by
// BASHY_PRINCIPAL (URN or bare name), else the OS account.
func ResolveCaller() CallerIdentity { return ResolveCallerWith(DetectAgentTool) }

// ResolveCallerWith is ResolveCaller with the harness detector supplied
// (callers that already own a detector seam pass it, so tests stub one thing).
func ResolveCallerWith(detect func() (string, bool)) CallerIdentity {
	if name := recordedHarness.Load(); name != nil {
		return CallerIdentity{Agent: *name}
	}
	var c CallerIdentity
	c.Instance, _ = SelfInstanceUUID()
	for _, key := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			c.Agent = v
			break
		}
	}
	raw := strings.TrimSpace(os.Getenv("BASHY_PRINCIPAL"))
	kind, name, _, urnErr := ParseURN(raw)
	if c.Agent == "" && urnErr == nil && kind == KindAgent {
		if id, ok := instanceID(name); !ok || id != c.Instance {
			c.Agent = name
		}
	}
	// An agent name that is itself an instance id names the instance.
	if id, ok := instanceID(c.Agent); ok {
		if c.Instance == "" {
			c.Instance = id
		}
		if id == c.Instance {
			c.Agent = ""
		}
	}
	if c.Agent == "" && c.Instance == "" {
		if tool, ok := detect(); ok && tool != "" {
			c.Agent = tool
		}
	}
	if c.IsAgent() {
		return c
	}
	switch {
	case urnErr == nil && kind == KindPerson:
		c.Person = name
	case urnErr != nil && raw != "":
		c.Person = raw
	default:
		c.Person = firstNonEmptyEnv("USER", "LOGNAME")
	}
	return c
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}
