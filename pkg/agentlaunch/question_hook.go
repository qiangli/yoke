// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package agentlaunch

import (
	"encoding/json"
	"slices"
	"strings"
)

// QuestionHookArgs lets a session's own permission questions reach its owner
// away from the terminal: the CLI hands each one to `bashy approve hook`.
// It is for sessions that stay open; a one-shot run still refuses at once.
// Only Claude Code has such a hook, and settings already on the command line
// are left alone.
func QuestionHookArgs(l Launch, bashy string) []string {
	if l.ToolName != "claude" || bashy == "" || slices.ContainsFunc(l.Args, func(a string) bool {
		return a == "--settings" || strings.HasPrefix(a, "--settings=")
	}) {
		return nil
	}
	quoted := "'" + strings.ReplaceAll(bashy, "'", `'\''`) + "'"
	settings, err := json.Marshal(map[string]any{"hooks": map[string]any{"PermissionRequest": []any{map[string]any{
		"matcher": "*",
		"hooks":   []any{map[string]any{"type": "command", "command": quoted + " approve hook", "timeout": 600}},
	}}}})
	if err != nil {
		return nil
	}
	return []string{"--settings", string(settings)}
}
