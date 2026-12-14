package telemetry

import "strings"

// The vocabulary and redaction predicates are pure string checks with no
// dependency on the shell middleware or the OTel SDK, and the portable half of
// this package (safeCommand, ReadHistory) calls them on every platform. They
// live in this untagged file so a build-constrained neighbour (exec.go,
// invocation.go and stage.go are all `!aix`) can never take them away from a
// target again: one definition per predicate, compiled everywhere.

func allowedVerb(verb string) bool {
	switch verb {
	case "discover", "find", "search", "build", "run", "call", "add", "remove", "list", "check", "guide", "shape", "suggest", "stats", "history", "export", "show", "query", "status", "help", "test":
		return true
	}
	return false
}

func allowedStage(stage string) bool {
	switch stage {
	case "profile", "inventory", "door", "query", "site_probe", "rank", "reference_fetch", "contained_agent", "tool_test", "conform_lint", "approval_wait", "register", "call", "discover", "build":
		return true
	}
	return false
}

func allowedDoor(door string) bool {
	switch door {
	case "", "search", "toolbox", "registry", "site", "api", "cli", "mcp", "channel", "browser", "inventory":
		return true
	}
	return false
}

// looksLikeSecretValue catches a credential ANYWHERE in an argv token.
//
// The first version matched only a PREFIX, and a test found the hole immediately:
//
//	curl -H "Authorization: Bearer sk-live-abcdef…"
//
// The flag is `-H`, which looks innocent. The credential is buried mid-string, inside a
// header. It sailed straight through and would have landed in a collector.
//
// The lesson is the one this whole day keeps teaching: THE THING YOU ARE LOOKING FOR IS
// NOT WHERE YOU EXPECT IT. Scan the whole token, and treat auth-bearing shapes as secret
// wherever they appear.
//
// Deliberately over-broad. Over-redacting a span costs a little debuggability; under-
// redacting one ships a live credential off the machine — and this repo leaked two keys
// into a transcript today, which is exactly how confident one should be here.
func looksLikeSecretValue(s string) bool {
	if len(s) < 12 {
		return false
	}
	lower := strings.ToLower(s)

	// An auth header carries a credential by definition, whatever shape it takes.
	if strings.Contains(lower, "bearer ") || strings.Contains(lower, "authorization:") {
		return true
	}

	// Known provider key shapes, ANYWHERE in the token — not merely at its start.
	for _, p := range []string{"sk-", "sk_", "ghp_", "gho_", "ghs_", "github_pat_", "xoxb-", "xoxp-", "akia", "glpat-", "hf_"} {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

// PlanningLabel accepts only bounded identifiers. Unlike safeCommand it
// rejects an entire path, even if the final component looks harmless.
func PlanningLabel(value string) string {
	if value == "" || value != safeCommand(value) {
		return "unknown"
	}
	return value
}
