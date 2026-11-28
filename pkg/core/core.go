// Package core is the bashy core: the stable, minimal set an agent can rely
// on without probing. It moves here from yoke pkg/src (Sprint 749 M0a) and
// keeps every definition unchanged; pkg/src delegates to it.
package core

import "sort"

// CoreVerbs is the locked core verb set from the Sprint 458 M0 record: the
// agent-model-tool-skill identity plane plus the supply-chain and
// coordination verbs. The ratchet fails on drift — add a verb here only by
// amending the record.
func CoreVerbs() []string {
	return []string{
		"agent", "model", "tool", "skill",
		"self", "src", "git", "dag",
		"commands", "inspect", "secret", "ask",
		"claim", "resource",
	}
}

var coreVerbSet = func() map[string]bool {
	m := map[string]bool{}
	for _, v := range CoreVerbs() {
		m[v] = true
	}
	return m
}()

// bashBuiltins is the bash 5.3 builtin set: the names the embedding shell
// resolves without forking. It is public shell knowledge (help/compgen), not
// implementation code; coreutils and the atlas never list it because the
// shell owns it and merges it in. "." and ":" are the POSIX special
// builtins, "[" is the test alias, and readonly is a builtin; time is a
// reserved word, not a builtin, so it is absent.
var bashBuiltins = map[string]bool{
	".": true, ":": true, "[": true,
	"alias": true, "bg": true, "bind": true, "break": true,
	"builtin": true, "caller": true, "cd": true, "command": true,
	"compgen": true, "complete": true, "compopt": true, "continue": true,
	"declare": true, "dirs": true, "disown": true, "echo": true,
	"enable": true, "eval": true, "exec": true, "exit": true,
	"export": true, "false": true, "fc": true, "fg": true,
	"getopts": true, "hash": true, "help": true, "history": true,
	"jobs": true, "kill": true, "let": true, "local": true,
	"logout": true, "mapfile": true, "popd": true, "printf": true,
	"pushd": true, "pwd": true, "read": true, "readarray": true,
	"readonly": true, "return": true, "set": true, "shift": true,
	"shopt": true, "source": true, "suspend": true, "test": true,
	"times": true, "trap": true, "true": true, "type": true,
	"typeset": true, "ulimit": true, "umask": true, "unalias": true,
	"unset": true, "wait": true,
}

// BuiltinNames returns the sorted bash builtin set, for the ratchet test.
func BuiltinNames() []string {
	out := make([]string, 0, len(bashBuiltins))
	for n := range bashBuiltins {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// IsBuiltin reports whether cmd is a bash 5.3 shell builtin.
func IsBuiltin(cmd string) bool { return bashBuiltins[cmd] }

// IsCoreVerb reports whether cmd is one of the 14 locked core verbs.
func IsCoreVerb(cmd string) bool { return coreVerbSet[cmd] }
