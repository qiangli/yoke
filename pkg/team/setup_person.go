package team

import "github.com/qiangli/yoke/pkg/bus"

var setupProveCaller = bus.ProveCaller
var setupMCPAncestor = bus.MCPAncestor

func setupPersonWriter() (caller, error) {
	if setupMCPAncestor() || bus.CurrentGatewayRecord().Present() {
		return caller{}, refuse("run the command in a plain terminal", "setup changes require a verified person, not an MCP or gateway request")
	}
	proof, err := setupProveCaller()
	if err != nil || !proof.Person {
		return caller{}, refuse("run the command in a plain terminal", "setup changes require a verified person")
	}
	actor, err := currentCaller(true)
	if err != nil {
		return caller{}, err
	}
	if err := requireSetupPerson(actor); err != nil {
		return caller{}, err
	}
	return actor, nil
}

func requireSetupPerson(actor caller) error {
	if !actor.person {
		return refuse("run the command in a plain terminal", "setup changes require a verified person")
	}
	return nil
}
