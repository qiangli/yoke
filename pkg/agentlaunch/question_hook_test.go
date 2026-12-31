package agentlaunch

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestQuestionHookArgs(t *testing.T) {
	args := QuestionHookArgs(Launch{ToolName: "claude"}, "/opt/my tools/bashy")
	if len(args) != 2 || args[0] != "--settings" || !json.Valid([]byte(args[1])) || !strings.Contains(args[1], `'/opt/my tools/bashy' approve hook`) {
		t.Fatalf("args = %q", args)
	}
	for name, l := range map[string]Launch{
		"another tool":           {ToolName: "codex"},
		"own settings":           {ToolName: "claude", Args: []string{"--settings", "{}"}},
		"own settings, one word": {ToolName: "claude", Args: []string{"--settings=x.json"}},
	} {
		if got := QuestionHookArgs(l, "/bashy"); got != nil {
			t.Errorf("%s: %q", name, got)
		}
	}
}
