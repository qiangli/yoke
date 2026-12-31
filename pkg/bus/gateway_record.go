package bus

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/qiangli/yoke/pkg/principal"
)

// GatewayRecord is display data for the single verb in a gateway child.
// It never participates in speaker, seat, or caller resolution.
type GatewayRecord struct {
	Owner     string
	Client    string
	Assistant bool
}

var gatewayRecord atomic.Pointer[GatewayRecord]

func SetGatewayRecord(owner, client string) {
	gatewayRecord.Store(&GatewayRecord{Owner: owner, Client: client, Assistant: owner != ""})
}

// SetGatewayAssistant marks a gateway verb child when the host OS cannot carry
// a verified owner pipe. A named agent keeps its own launch identity.
func SetGatewayAssistant() {
	if r := gatewayRecord.Load(); r != nil && r.Owner != "" {
		return
	}
	gatewayRecord.Store(&GatewayRecord{Assistant: true})
}

func CurrentGatewayRecord() GatewayRecord {
	r := gatewayRecord.Load()
	if r == nil {
		return GatewayRecord{}
	}
	if r.Owner == "" && r.Assistant && hasNamedAgentIdentity() {
		return GatewayRecord{}
	}
	return *r
}

func hasNamedAgentIdentity() bool {
	if s, ok := CurrentSpeaker(); ok && s.Name != "" && s.Channel == "" {
		return true
	}
	stamp := strings.TrimSpace(os.Getenv("BASHY_PRINCIPAL"))
	if _, ok := agentNameFromPrincipal(stamp); ok {
		return true
	}
	if selfInstanceIDFromEnv(stamp) != "" {
		return true
	}
	if _, ok := principal.SelfInstanceUUID(); ok {
		return true
	}
	_, ok := declaredAgentIdentity()
	return ok
}

func (r GatewayRecord) Present() bool {
	return r.Owner != "" || r.Assistant
}

func (r GatewayRecord) Author() string {
	if r.Owner != "" {
		return r.Owner
	}
	if r.Assistant {
		return "assistant via gateway"
	}
	return ""
}

func (r GatewayRecord) String() string {
	if r.Owner == "" {
		if r.Assistant {
			return "assistant via gateway"
		}
		return ""
	}
	if r.Client == "" {
		return r.Owner + " via gateway"
	}
	return r.Owner + " via " + r.Client
}

func (r GatewayRecord) Identity() *principal.Identity {
	if !r.Present() {
		return nil
	}
	id := &principal.Identity{Tool: "gateway", ModelSource: principal.ModelUnknown}
	if r.Owner != "" {
		id.StartedBy = []principal.Starter{{Kind: "person", Name: r.Owner}}
	}
	if r.Client != "" {
		id.Model, id.ModelSource = r.Client, principal.ModelDeclared
	}
	return id
}

// DirectMCPParent checks the executable and entry point before the verb
// reads a private descriptor from its server.
func DirectMCPParent() bool {
	exe, args := processCommand(os.Getppid())
	if len(args) < 3 || args[1] != "mcp" || args[2] != "serve" || exe == "" || shellInvoked(args) {
		return false
	}
	self, err := os.Executable()
	if err != nil || self == "" {
		return false
	}
	fa, errA := os.Stat(exe)
	fb, errB := os.Stat(self)
	return errA == nil && errB == nil && os.SameFile(fa, fb)
}

// DirectGatewayRunParent identifies the one-command pull gate.
func DirectGatewayRunParent() bool {
	exe, args := processCommand(os.Getppid())
	self, err := os.Executable()
	return err == nil && sameGatewayFile(exe, self) && len(args) >= 3 && args[1] == "gateway" && args[2] == "run" && !shellInvoked(args)
}

// DirectConductorParent accepts the installed sibling outpost, or this
// executable running the weave conductor. Never resolve either via PATH.
func DirectConductorParent() bool {
	exe, args := processCommand(os.Getppid())
	self, err := os.Executable()
	if err != nil || shellInvoked(args) {
		return false
	}
	return sameGatewayFile(exe, filepath.Join(filepath.Dir(self), "outpost")) ||
		(sameGatewayFile(exe, self) && len(args) >= 3 && args[1] == "weave" && args[2] == "conduct")
}

func sameGatewayFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// MCPAncestor identifies the local MCP server even when a shell separates it
// from a command. Its terminal ancestry does not authenticate the requester.
func MCPAncestor() bool {
	return NearestAncestor(func(pid int) bool {
		_, args := processCommand(pid)
		return len(args) >= 3 && args[1] == "mcp" && args[2] == "serve"
	}) != 0
}
