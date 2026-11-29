package fleet

import (
	"os"
	"path/filepath"
	"strings"

	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
)

// Scope values for IntegrationFile.
const (
	ScopeUser    = "user"
	ScopeProject = "project"
)

// ExpandIntegrationPath expands ~ and $VAR, ${VAR}, ${VAR:-default} in an
// integration path against getenv (os.Getenv when nil). An unset variable
// with no default expands to "", so "${CODEX_HOME:-~/.codex}/skills" follows
// the variable and falls back to the documented home.
func ExpandIntegrationPath(p, home string, getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	p = os.Expand(strings.TrimSpace(p), func(v string) string {
		name, def, hasDef := strings.Cut(v, ":-")
		if val := getenv(name); val != "" {
			return val
		}
		if hasDef {
			return def
		}
		return ""
	})
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// Integrated reports whether the tool declares any integration surface.
func Integrated(t Tool) bool {
	i := t.Integration
	return i.Detect != "" || len(i.Skills.User) > 0 || len(i.Skills.Project) > 0 ||
		len(i.Instructions) > 0 || i.MCP != nil || i.ShellEnv != ""
}

type ToolIntegration = corefleet.ToolIntegration

type IntegrationSkills = corefleet.IntegrationSkills

type IntegrationFile = corefleet.IntegrationFile

type IntegrationMCP = corefleet.IntegrationMCP
