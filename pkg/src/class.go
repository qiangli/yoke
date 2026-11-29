package src

import (
	"sort"

	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/core"
)

// Class is the invariant class axis: where a command comes from and what
// may change it. It derives from the atlas origin axis plus the core verb
// list — never from package layout or tier. Commands classify as core,
// skill, or external; "protected" lives in the path vocabulary (PathClass),
// never on a command.
type Class string

const (
	// ClassCore is the immutable userland: bash builtins, POSIX-required and
	// GNU coreutils names, the POSIX-provider externals, and the core verbs.
	// It doubles as the core tier of PathClass.
	ClassCore Class = "core"
	// ClassProtected is the path tier of guard-rail files: returned only by
	// PathClass, never by ClassOf.
	ClassProtected Class = "protected"
	// ClassSkill is everything else that ships in-process: the agent skill
	// surface (M3b owns skills proper). It doubles as the PathClass default
	// for editable paths.
	ClassSkill Class = "skill"
	// ClassExternal is bin-managed: downloaded, verified and exec'd, never
	// linked — the supply-chain policy's third-party boundary.
	ClassExternal Class = "external"
)

// Classes returns the closed class vocabulary, shared by commands (core,
// skill, external) and paths (core, protected, skill).
func Classes() []string {
	return []string{string(ClassCore), string(ClassProtected), string(ClassSkill), string(ClassExternal)}
}

// CommandClasses returns the ClassOf vocabulary: core, skill, external.
// Protection is per path, not per command, so ClassOf never returns
// protected.
func CommandClasses() []string {
	return []string{string(ClassCore), string(ClassSkill), string(ClassExternal)}
}

// CoreVerbs is the five-verb set fixed by Sprint 749 M1. It
// lives in the core module (Sprint 749); the ratchet fails on drift.
func CoreVerbs() []string { return core.CoreVerbs() }

// BuiltinNames returns the sorted bash builtin set, for the ratchet test.
func BuiltinNames() []string { return core.BuiltinNames() }

// IsBuiltin reports whether cmd is a bash 5.3 shell builtin.
func IsBuiltin(cmd string) bool { return core.IsBuiltin(cmd) }

// IsCoreVerb reports whether cmd is one of the locked core verbs.
func IsCoreVerb(cmd string) bool { return core.IsCoreVerb(cmd) }

var gnuSet = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range atlas.GNUCoreutilsUpstream() {
		m[n] = true
	}
	return m
}()

// posixProviderFront is the provisioner in front of the POSIX external
// providers: it downloads and compiles them, so it is governed like them.
const posixProviderFront = "posix-providers"

// ClassOf returns the invariant class of cmd: core, skill, or external,
// derived in this order:
//
//  1. core verbs, bash builtins, POSIX-required and GNU coreutils names,
//     and the POSIX-provider front — the immutable userland;
//  2. bin-managed externals (atlas OriginExternal) — the exec'd boundary;
//  3. everything else — the skill surface.
//
// Protection is per path (PathClass), not per command: a skill-tier command
// implemented under a protected path stays skill, and `src show` lists its
// protected_parts separately.
//
// ClassOf is total: every name classifies, so the ratchet's "no command
// lacks a class" holds by construction and the test pins the derivation.
func ClassOf(cmd string) Class {
	if core.IsCoreVerb(cmd) || core.IsBuiltin(cmd) {
		return ClassCore
	}
	if atlas.IsPosixRequired(cmd) || gnuSet[cmd] || cmd == posixProviderFront {
		return ClassCore
	}
	// The linked git front door is builtin optional. Its atlas origin
	// describes the managed Git distribution it can invoke.
	if cmd == "git" {
		return ClassSkill
	}
	if e, ok := atlas.Lookup(cmd); ok && e.Origin == atlas.OriginExternal {
		return ClassExternal
	}
	return ClassSkill
}

// AtlasCommands returns every command the atlas catalogues (in-process tools
// plus front-door verbs), sorted. The ratchet iterates this set.
func AtlasCommands() []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range atlas.ToolNames() {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, n := range atlas.VerbNames() {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}
