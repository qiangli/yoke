package kb

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/mcp"
	"github.com/spf13/pflag"
)

const mcpSearchUsage = `kb_search QUERY [flags]`

// SearchSchema projects the `kb search` parameters (including --mode and store
// selectors) onto an MCP ArgSchema so CLI and MCP share one surface.
func SearchSchema() tool.ArgSchema {
	s := tool.ArgSchema{
		Positionals: []tool.ArgParameter{{Name: "query", Type: "string", Required: false}},
	}
	root := NewKBCmd()
	var searchCmd = root
	for _, sub := range root.Commands() {
		if sub.Name() == "search" {
			searchCmd = sub
			break
		}
	}
	seen := map[string]bool{}
	addFlag := func(f *pflag.Flag) {
		if seen[f.Name] {
			return
		}
		seen[f.Name] = true
		af := tool.ArgFlag{Name: f.Name, Shorthand: f.Shorthand, Type: mcpFlagType(f)}
		if f.Name == "mode" {
			af.Enum = []string{ModeAuto, ModeLexical, ModeSemantic, ModeHybrid}
			af.Default = ModeAuto
		}
		s.Flags = append(s.Flags, af)
	}
	searchCmd.Flags().VisitAll(addFlag)
	root.PersistentFlags().VisitAll(addFlag)
	return s
}

func mcpFlagType(f *pflag.Flag) string {
	switch f.Value.Type() {
	case "bool":
		return "bool"
	case "int", "int64":
		return "int"
	default:
		return "string"
	}
}

// MCPSearchCommand exposes `kb search` as the typed `kb_search` MCP tool.
// It runs the exact same Cobra `kb search` command with `--json` enabled so
// CLI and MCP share one flag parser, one ranking engine, and one JSON result.
func MCPSearchCommand() mcp.RegisteredCommand {
	schema := SearchSchema()
	return mcp.RegisteredCommand{
		Name:     "kb_search",
		Synopsis: "Search kb pages by words and meaning (auto|lexical|semantic|hybrid)",
		Usage:    mcpSearchUsage,
		Schema:   &schema,
		Effects:  []string{"fs.read", "db.read"},
		Run: func(ctx context.Context, argv []string, stdin, dir string) (string, string, int) {
			rootFlags := map[string]bool{"dir": true, "ring": true, "repo": true, "user": true, "base-dir": true}
			var pre, post []string
			hasJSON := false
			for i := 0; i < len(argv); i++ {
				a := argv[i]
				if a == "--json" || a == "--json=true" || a == "--json=false" {
					hasJSON = true
				}
				if strings.HasPrefix(a, "--") {
					name, _, hasEq := strings.Cut(strings.TrimPrefix(a, "--"), "=")
					// --repo is both a root bool persistent flag and a search string flag;
					// pass it to search unless bare boolean form is used.
					if rootFlags[name] && name != "repo" {
						pre = append(pre, a)
						if !hasEq && name != "user" && i+1 < len(argv) {
							i++
							pre = append(pre, argv[i])
						}
						continue
					}
				}
				post = append(post, a)
			}
			if !hasJSON {
				post = append([]string{"--json"}, post...)
			}
			fullArgs := append(pre, append([]string{"search"}, post...)...)
			cmd := NewKBCmd()
			cmd.SetContext(ctx)
			var out, errb bytes.Buffer
			cmd.SetArgs(fullArgs)
			cmd.SetIn(strings.NewReader(stdin))
			cmd.SetOut(&out)
			cmd.SetErr(&errb)
			if err := cmd.Execute(); err != nil {
				fmt.Fprintln(&errb, err)
				return out.String(), errb.String(), 1
			}
			return out.String(), errb.String(), 0
		},
	}
}
