package secrets

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Check direct process creation in the completion, probe and certification
// packages. Fixed utility commands and explicitly reviewed non-agent starts
// are outside the worker boundary.
func TestAgentStartsUseWorkerEnvironment(t *testing.T) {
	reviewed := map[string]int{
		// Editor, podman, workspace setup and administrative bashy wrappers.
		"cli.go:runEdit:editor":                                1,
		"booth_sealed.go:boothSealedPodman:bin":                1,
		"gateway_directive.go:planGatewayDirective:argv[0]":    1,
		"gateway_directive.go:executeGatewayDirective:argv[0]": 1, // delegate branch uses DelegateWorkerEnv
		"weave_agent.go:weaveRunWorkspacePreflight:argv[0]":    1,
		"weave_heartbeat.go:runWeaveHeartbeat:self":            1,
		"weave_heartbeat_unix.go:weaveHeartbeatDaemonize:self": 1,
		"weave_impl.go:weaveSpawnResumeWrapper:exe":            1, // re-enters runWeaveStart
		"weave_impl.go:runWeaveShell:shell":                    1,
		// These launchers already set the environment through WorkerEnv.
		"weave_tools.go:liveProbeReady:tool":      1,
		"weave_autopilot.go:Run:m.Bin":            1,
		"weave_impl.go:runWeaveStart:toolArgs[0]": 1,
	}

	for _, dir := range []string{"craft", "skills", "llmbudget", "capability", "weave"} {
		err := filepath.WalkDir(filepath.Join("..", dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			set := token.NewFileSet()
			f, err := parser.ParseFile(set, path, nil, 0)
			if err != nil {
				return err
			}
			execPackage := "exec"
			for _, imp := range f.Imports {
				if imp.Path.Value == `"os/exec"` && imp.Name != nil {
					execPackage = imp.Name.Name
				}
			}
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					pkg, ok := sel.X.(*ast.Ident)
					if !ok || pkg.Name != execPackage {
						return true
					}
					index := 0
					switch sel.Sel.Name {
					case "CommandContext":
						index = 1
					case "Command":
					default:
						return true
					}
					if len(call.Args) <= index {
						return true
					}
					if literal, ok := call.Args[index].(*ast.BasicLit); ok && literal.Kind == token.STRING {
						if !slices.Contains([]string{`"claude"`, `"codex"`, `"agy"`, `"opencode"`, `"ycode"`, `"genie"`}, literal.Value) {
							return true
						}
					}
					var executable bytes.Buffer
					if err := format.Node(&executable, set, call.Args[index]); err != nil {
						t.Fatal(err)
					}
					if executable.String() == "gitBin()" {
						return true
					}
					key := filepath.Base(path) + ":" + fn.Name.Name + ":" + executable.String()
					if reviewed[key] > 0 {
						reviewed[key]--
					} else {
						t.Errorf("%s %s directly starts %s; use the worker launcher or document the utility", set.Position(call.Pos()), fn.Name.Name, executable.String())
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
