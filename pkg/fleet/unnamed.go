package fleet

import "strings"

// UnnamedAgent is the name of a session that an agent started without giving
// it a name. It is an agent's name, so nothing meant for the person alone
// opens to it, and it is nobody's own name: no seat, roster entry, rule,
// claim or lease is held under it. Every such session carries the same value,
// so two of them are never the same holder either.
const UnnamedAgent = "unnamed-agent"

// IsUnnamedAgent reports whether name, bare or as an agent URN, is the name of
// a session started without one.
func IsUnnamedAgent(name string) bool {
	name = strings.TrimSpace(name)
	if len(name) > len("dhnt:agent/") && strings.EqualFold(name[:len("dhnt:agent/")], "dhnt:agent/") {
		name = name[len("dhnt:agent/"):]
	}
	return strings.EqualFold(name, UnnamedAgent)
}
