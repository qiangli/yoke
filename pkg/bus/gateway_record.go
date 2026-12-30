package bus

import (
	"os"
	"sync/atomic"

	"github.com/qiangli/yoke/pkg/principal"
)

// GatewayRecord is display data for the single verb in a gateway child.
// It never participates in speaker, seat, or caller resolution.
type GatewayRecord struct{ Owner, Client string }

var gatewayRecord atomic.Pointer[GatewayRecord]

func SetGatewayRecord(owner, client string) {
	gatewayRecord.Store(&GatewayRecord{Owner: owner, Client: client})
}

func CurrentGatewayRecord() GatewayRecord {
	if r := gatewayRecord.Load(); r != nil {
		return *r
	}
	return GatewayRecord{}
}

func (r GatewayRecord) String() string {
	if r.Owner == "" {
		return ""
	}
	if r.Client == "" {
		return r.Owner + " via gateway"
	}
	return r.Owner + " via " + r.Client
}

func (r GatewayRecord) Identity() *principal.Identity {
	id := &principal.Identity{Tool: "gateway", ModelSource: principal.ModelUnknown, StartedBy: []principal.Starter{{Kind: "person", Name: r.Owner}}}
	if r.Client != "" {
		id.Model, id.ModelSource = r.Client, principal.ModelDeclared
	}
	return id
}

// DirectMCPParent checks the executable and entry point before the verb
// reads a private descriptor from its server.
func DirectMCPParent() bool {
	exe, args := processCommand(os.Getppid())
	self, err := os.Executable()
	return err == nil && exe == self && len(args) >= 3 && args[1] == "mcp" && args[2] == "serve"
}
