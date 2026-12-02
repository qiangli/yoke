// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package atlas

import "slices"

// TypedTool is one typed gateway tool over a single subcommand of a mixed
// verb: `shape_show {host, app, id}` instead of `run ["shape", "show", ...]`.
// It is the one table both gateway routes read (the loopback sync server and
// the pull conductor), so a tool has the same effects and the same gate on
// either route. Effects are the subcommand's own, in atlas vocabulary; Gated
// is the subset that settles through the pull route's digest-bound approval.
// A spend that is not in Gated is admitted by the owner's inference budget
// when the shaping agent is launched, not by an approval.
type TypedTool struct {
	Name    string   // tool name, e.g. shape_show
	Verb    string   // atlas verb, e.g. shape
	Sub     string   // subcommand, e.g. show
	Doc     string   // one line for tools/list
	Operand string   // "" (app only), "id", "request" or "level": what follows APP
	Effects []string // the subcommand's effects
	Gated   []string // effects that need the digest-bound approval
}

var typedTools = []TypedTool{
	{Name: "shape_list", Verb: "shape", Sub: "status", Effects: []string{EffRead},
		Doc: "List a shaped app's active version and its candidates."},
	{Name: "shape_show", Verb: "shape", Sub: "show", Operand: "id", Effects: []string{EffRead},
		Doc: "Inspect one candidate: request, status, revisions and verdict."},
	{Name: "shape_diff", Verb: "shape", Sub: "diff", Operand: "id", Effects: []string{EffRead},
		Doc: "Show a candidate's patch against the active version."},
	{Name: "shape_preview", Verb: "shape", Sub: "preview", Operand: "id", Effects: []string{EffRead, EffExec},
		Doc: "Return the isolated preview of a candidate; the active version is untouched."},
	{Name: "shape_verify", Verb: "shape", Sub: "verify", Operand: "id", Effects: []string{EffRead, EffExec},
		Doc: "Run the trusted verifier on a candidate and report its verdict."},
	{Name: "shape_wish", Verb: "shape", Sub: "wish", Operand: "request",
		Effects: []string{EffRead, EffWrite, EffNet, EffExec, EffSpend, EffPersist},
		Doc:     "Ask for a change in words. Creates a candidate for owner approval, within the owner's inference budget; a member without shape scope files a request on the owner's queue instead."},
	{Name: "shape_approve", Verb: "shape", Sub: "approve", Operand: "id",
		Effects: []string{EffRead, EffWrite, EffDestroy, EffPersist}, Gated: []string{EffDestroy},
		Doc: "Owner only: verify again and activate a candidate. Raises a digest-bound approval; nothing changes until it is approved."},
	{Name: "shape_autonomy", Verb: "shape", Sub: "autonomy", Operand: "level",
		Effects: []string{EffRead, EffWrite, EffPersist},
		Doc:     "Owner only: read the app's autonomy level, or set it to observe, approve, auto or unset (optionally for one represented user). Setting auto from here raises one digest-bound approval the owner confirms; narrowing is immediate. Never raised by a delegated agent."},
	{Name: "shape_undo", Verb: "shape", Sub: "undo",
		Effects: []string{EffRead, EffWrite, EffDestroy, EffPersist}, Gated: []string{EffDestroy},
		Doc: "Owner only: restore the previous version through the trusted gate. Raises a digest-bound approval."},
}

// TypedTools returns the typed gateway tools in listing order.
func TypedTools() []TypedTool {
	out := make([]TypedTool, len(typedTools))
	for i, t := range typedTools {
		t.Effects, t.Gated = slices.Clone(t.Effects), slices.Clone(t.Gated)
		out[i] = t
	}
	return out
}

// LookupTypedTool finds a typed gateway tool by name.
func LookupTypedTool(name string) (TypedTool, bool) {
	for _, t := range TypedTools() {
		if t.Name == name {
			return t, true
		}
	}
	return TypedTool{}, false
}

// Argv is the one command line a typed tool stands for: VERB SUB APP
// [OPERAND] --json. The pull conductor refuses a typed directive whose argv
// is anything else, so a tool name can never lend its gate to another
// command.
func (t TypedTool) Argv(app, operand string) []string {
	argv := []string{t.Verb, t.Sub, app}
	if t.Operand != "" {
		argv = append(argv, operand)
	}
	return append(argv, "--json")
}
