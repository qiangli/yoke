package fleet

import (
	"fmt"
	"strings"
)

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

// UnnamedAgentRefusal is the error of a verb that takes or reads something
// under a name alone when that name is UnnamedAgent: every session started
// without a name carries it, so what one took another could use. It says how
// to start the session with a name of its own.
func UnnamedAgentRefusal(verb string) error {
	return fmt.Errorf("%s: %q is the name of every session that an agent started without a name, "+
		"so nothing is taken, held or read under it.\n"+
		"  start the session with a name of its own: register one with `bashy agent add NAME --tool T --model M`\n"+
		"  and start it with `bashy chat --agent NAME` (a bare tool or tool:model gives it no name)", verb, UnnamedAgent)
}
