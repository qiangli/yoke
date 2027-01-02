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
		"fix_session.go:fixObservation:self":                   1, // reads diagnostic metadata
		"fix_session.go:finish:self":                           1, // invokes bashy fix
		"cli.go:runEdit:editor":                                1,
		"booth_sealed.go:boothSealedPodman:bin":                1,
		"gateway_directive.go:planGatewayDirective:bin":        1, // the paired bashy, runs its own gate
		"gateway_directive.go:executeGatewayDirective:bin":     1, // delegate branch uses DelegateWorkerEnv
		"weave_agent.go:weaveRunWorkspacePreflight:argv[0]":    1,
		"weave_heartbeat.go:runWeaveHeartbeat:self":            1,
		"weave_heartbeat_unix.go:weaveHeartbeatDaemonize:self": 1,
		"weave_impl.go:weaveSpawnResumeWrapper:exe":            1, // re-enters runWeaveStart
		"weave_impl.go:workspaceShell:shell":                   2, // interactive weave shell, with -i for Bashy
		// These launchers already set the environment through WorkerEnv.
		"weave_tools.go:liveProbeReady:tool":      1,
		"weave_autopilot.go:Run:m.Bin":            1,
		"weave_impl.go:runWeaveStart:toolArgs[0]": 1,
	}

	// A chat launch sets its environment through a shared helper. The launch
	// site must call every helper named here, and each helper must itself call
	// WorkerEnv, directly or through the one further helper named in chatChain
	// (checked after the walk), so the call cannot move out of sight.
	chatLaunches := map[string][]string{
		"chat.go:agentCommandWithNotice:bin": {"agentChildEnvFor"},
		"interact.go:Interact:tool":          {"nativeChildEnv", "agentChildEnvFor"},
	}
	chatChain := map[string]string{
		"nativeChildEnv":     "WorkerEnv",
		"agentChildEnvFor":   "agentChildNamesEnv",
		"agentChildNamesEnv": "WorkerEnv",
	}
	chatHelpers := map[string]*ast.FuncDecl{}
	for _, dir := range []string{"craft", "skills", "llmbudget", "capability", "weave", "chat", "meet"} {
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
				if chatChain[fn.Name.Name] != "" && dir == "chat" && fn.Recv == nil {
					chatHelpers[fn.Name.Name] = fn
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
						if !slices.Contains([]string{`"claude"`, `"codex"`, `"agy"`, `"opencode"`, `"ycode"`, `"genie"`, `"muse"`}, literal.Value) {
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
					if shared := chatLaunches[key]; len(shared) > 0 {
						for _, helper := range shared {
							if !callsWorkerEnv(fn, helper) {
								t.Errorf("%s must set the worker environment through %s", set.Position(call.Pos()), helper)
							}
						}
					} else if reviewed[key] > 0 {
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
	for name, next := range chatChain {
		if fn := chatHelpers[name]; fn == nil {
			t.Errorf("pkg/chat has no function %s; the chat launches set the worker environment through it", name)
		} else if !callsWorkerEnv(fn, next) {
			t.Errorf("pkg/chat %s must call %s: the chat launches reach secrets.WorkerEnv through it", name, next)
		}
	}
}

func callsWorkerEnv(fn *ast.FuncDecl, name string) bool {
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			switch target := call.Fun.(type) {
			case *ast.Ident:
				found = found || target.Name == name
			case *ast.SelectorExpr:
				found = found || target.Sel.Name == name
			}
		}
		return !found
	})
	return found
}
