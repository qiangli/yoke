package principal

import "github.com/qiangli/yoke/pkg/fleet"

// UnnamedAgent is the name of a session that an agent started without giving
// it a name. See fleet.UnnamedAgent.
const UnnamedAgent = fleet.UnnamedAgent

// IsUnnamedAgent reports whether name, bare or as an agent URN, is the name of
// a session started without one.
func IsUnnamedAgent(name string) bool { return fleet.IsUnnamedAgent(name) }
