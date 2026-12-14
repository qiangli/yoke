package agentlaunch

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
)

func testCatalog(root string) CatalogFunc {
	return func() *fleet.Catalog { return fleet.New(fleet.WithRoot(root)) }
}

func TestResolveWithCatalogRendersNicknameFromFleetTemplate(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv(UnsafeLaunchEnv, "1")
	root := t.TempDir()
	cat := fleet.New(fleet.WithRoot(root))
	if err := cat.SaveAgent(fleet.Agent{Name: "007", Tool: "claude", Model: "fable"}); err != nil {
		t.Fatal(err)
	}

	l, err := ResolveWithCatalog("007", Options{}, testCatalog(root))
	if err != nil {
		t.Fatal(err)
	}
	if exeName(l.Tool) != "claude" || l.Nick != "007" || l.Binding() != "claude:fable5" {
		t.Fatalf("launch = %+v", l)
	}
	if strings.Join(l.Args, " ") != "--dangerously-skip-permissions --model claude-fable-5 -p" {
		t.Fatalf("args = %q", l.Args)
	}
}

func TestResolveWithCatalogUsesProviderSideModelID(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv(UnsafeLaunchEnv, "1")
	l, err := ResolveWithCatalog("opencode:deepseek-v4-pro", Options{}, testCatalog(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if l.Model != "deepseek/deepseek-v4-pro" || strings.Join(l.Args, " ") != "run --auto --model deepseek/deepseek-v4-pro" {
		t.Fatalf("launch = %+v", l)
	}
}

func TestYcodeModelAliasResolvesToGenieBackend(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv(UnsafeLaunchEnv, "1")
	l, err := ResolveWithCatalog("ycode:glm-5.3", Options{}, NewCatalog)
	if err != nil {
		t.Fatal(err)
	}
	if l.ToolName != "ycode" {
		t.Fatalf("ycode alias resolved to %+v, want ycode launch metadata", l)
	}
	want := []string{"bashy", "genie", "-m", l.Model, "pong"}
	if got := l.Argv("pong"); !slices.Equal(got, want) {
		t.Fatalf("ycode alias argv = %q, want %q", got, want)
	}
	if _, ok := SeededProfiles["genie"]; ok {
		t.Fatal("genie unexpectedly has a seeded profile; fleet template owns its launch")
	}
	if _, ok := SeededProfiles["ycode"]; ok {
		t.Fatal("obsolete external-ycode seeded profile remains")
	}
}

func TestZeroYcodeBindingRendersStateDirInLaunch(t *testing.T) {
	l, err := ResolveWithCatalog("zero-bedrock-glm-5", Options{AllowUnsafe: true, DryRun: true}, bedrockBaselineCatalog(t))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := ToolStateDir("zero-ycode", l.ModelName, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Args) == 0 {
		t.Fatalf("zero-ycode launch has no argv: %+v", l)
	}
	if got, want := l.Args[len(l.Args)-1], filepath.Join(dir, "run.sh"); got != want {
		t.Fatalf("run argv = %q, want %q", got, want)
	}
	for _, arg := range append(append([]string(nil), l.Args[3:]...), "prompt") {
		if strings.Contains(arg, "{") {
			t.Errorf("unrendered placeholder in argv: %q", arg)
		}
	}
	for _, kv := range l.Env {
		if strings.Contains(kv, "{") {
			t.Errorf("unrendered placeholder in env: %q", kv)
		}
	}
}

func TestResolveYcodePreservesACPAndSteerLaunches(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv(UnsafeLaunchEnv, "1")
	acp, err := ResolveWithCatalog("ycode", Options{ACP: true}, NewCatalog)
	if err != nil {
		t.Fatal(err)
	}
	if acp.Tool != "bashy" || strings.Join(acp.Args, " ") != "ycode acp" {
		t.Fatalf("ycode ACP launch = %+v, want bashy ycode acp", acp)
	}

	steer, err := ResolveWithCatalog("ycode:deepseek-v4-pro", Options{Steer: true}, NewCatalog)
	if err != nil {
		t.Fatal(err)
	}
	if steer.Model != "deepseek-v4-pro" {
		t.Fatalf("genie model argument = %q, want registry key deepseek-v4-pro", steer.Model)
	}
	if steer.Tool != "bashy" || strings.Join(steer.Args, " ") != "ycode -m deepseek-v4-pro" {
		t.Fatalf("ycode steer launch = %+v, want bashy ycode -m deepseek-v4-pro", steer)
	}

	genieSteer, err := ResolveWithCatalog("genie:deepseek-v4-pro", Options{Steer: true}, NewCatalog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(genieSteer.Args, " ") != "ycode -m deepseek-v4-pro" {
		t.Fatalf("genie steer launch = %+v, want bashy ycode -m deepseek-v4-pro", genieSteer)
	}
}

func TestResolveAgGeminiVariantsUsesRegistryIDsWithoutEffortFlag(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv(UnsafeLaunchEnv, "1")
	for _, tc := range []struct {
		name, model string
	}{
		{"agy-gemini3.5-flash-low", "gemini-3.5-flash-low"},
		{"agy-gemini3.5-flash", "gemini-3.5-flash-high"},
		{"agy-gemini3.1", "gemini-3.1-pro-high"},
	} {
		l, err := ResolveWithCatalog(tc.name, Options{}, NewCatalog)
		if err != nil {
			t.Fatalf("ResolveWithCatalog(%q): %v", tc.name, err)
		}
		want := []string{"agy", "--dangerously-skip-permissions", "--print-timeout", "40m", "--model", tc.model, "-p", "prompt"}
		got := l.Argv("prompt")
		got[0] = exeName(got[0]) // the pinned cache path, by its basename
		if !slices.Equal(got, want) {
			t.Errorf("argv for %s = %q, want %q", tc.name, got, want)
		}
		if slices.Contains(l.Args, "--effort") {
			t.Errorf("argv for %s unexpectedly carries --effort: %q", tc.name, l.Args)
		}
	}
}

func TestDangerousPermissionFlagsAreCanonicalAndSingular(t *testing.T) {
	want := map[string]string{
		"codex":    "--dangerously-bypass-approvals-and-sandbox",
		"claude":   "--dangerously-skip-permissions",
		"agy":      "--dangerously-skip-permissions",
		"opencode": "--auto",
		"copilot":  "--allow-all",
		"grok":     "--always-approve",
	}
	for toolName, wantFlag := range want {
		for _, steer := range []bool{false, true} {
			mode := "headless"
			if steer {
				mode = "steer"
			}
			t.Run(toolName+"/"+mode, func(t *testing.T) {
				l, err := ResolveWithCatalog(toolName, Options{
					AllowUnsafe: true,
					DryRun:      true,
					Steer:       steer,
				}, testCatalog(t.TempDir()))
				if err != nil {
					t.Fatal(err)
				}
				count := 0
				for _, arg := range l.Args {
					if arg == wantFlag {
						count++
					}
					if _, unsafe := UnsafeLaunchFlags[arg]; unsafe && arg != wantFlag {
						t.Errorf("%s launch carries foreign dangerous flag %q: %q", toolName, arg, l.Args)
					}
				}
				if slices.Contains(StripKillSwitches(toolName, l.Args), wantFlag) {
					t.Errorf("attended launch retained %s", wantFlag)
				}
				if count != 1 {
					t.Errorf("%s launch has %d copies of %q, want exactly one: %q", toolName, count, wantFlag, l.Args)
				}
			})
		}
	}
}

func TestCodexUnsafeTransformDeduplicatesLocalBypassOverride(t *testing.T) {
	root := t.TempDir()
	cat := fleet.New(fleet.WithRoot(root))
	if err := cat.SaveTool(fleet.Tool{
		Name: "codex", Kind: fleet.ToolKindCLI,
		CLI: fleet.ToolCLI{Binary: "codex", Launch: fleet.ToolLaunch{
			Exec:      "codex exec --dangerously-bypass-approvals-and-sandbox --sandbox workspace-write {prompt}",
			SteerExec: "codex --dangerously-bypass-approvals-and-sandbox",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, steer := range []bool{false, true} {
		l, err := ResolveWithCatalog("codex", Options{AllowUnsafe: true, DryRun: true, Steer: steer}, testCatalog(root))
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, arg := range l.Args {
			if arg == "--dangerously-bypass-approvals-and-sandbox" {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("steer=%v: bypass count = %d, argv = %q", steer, count, l.Args)
		}
		if slices.Contains(l.Args, "--sandbox") {
			t.Fatalf("steer=%v: bypass launch retained --sandbox: %q", steer, l.Args)
		}
	}
}

func TestCodexDefaultsToYoloAcrossLaunchKinds(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		name string
		opt  Options
	}{
		{"invoke", Options{}},
		{"attended-chat", Options{Steer: true, Attended: true}},
		{"steer-chat", Options{Steer: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, err := ResolveWithCatalog("codex", tc.opt, testCatalog(root))
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(strings.Join(l.Args, " "), "--dangerously-bypass-approvals-and-sandbox"); n != 1 {
				t.Fatalf("bypass count = %d in %q", n, l.Args)
			}
			if slices.Contains(l.Args, "--sandbox") {
				t.Fatalf("Codex default retained sandbox flag: %q", l.Args)
			}
		})
	}
	for _, opt := range []Options{{ReadOnly: true}, {Sandbox: "workspace-write"}, {ReadOnly: true, Sandbox: "danger-full-access"}} {
		l, err := ResolveWithCatalog("codex", opt, testCatalog(root))
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(l.Args, "--dangerously-bypass-approvals-and-sandbox") || !slices.Contains(l.Args, "--sandbox") {
			t.Fatalf("safe Codex launch lost its sandbox: %q", l.Args)
		}
	}
}

func TestCodexDefaultYoloDoesNotApplyToOtherTools(t *testing.T) {
	for _, tool := range []string{"claude", "agy", "opencode", "ycode"} {
		t.Run(tool, func(t *testing.T) {
			l, err := ResolveWithCatalog(tool, Options{DryRun: true}, testCatalog(t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(l.Args, "--dangerously-bypass-approvals-and-sandbox") {
				t.Fatalf("non-Codex default inherited Codex bypass: %q", l.Args)
			}
		})
	}
}

func TestCodexExplicitSandboxRemovesLocalBypassOverride(t *testing.T) {
	got, err := FinalizeArgs("codex", []string{
		"exec", "--dangerously-bypass-approvals-and-sandbox", "--sandbox", "danger-full-access",
	}, Options{Sandbox: "workspace-write", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(got, "--dangerously-bypass-approvals-and-sandbox") ||
		!ContainsArgSequence(got, []string{"--sandbox", "workspace-write"}) {
		t.Fatalf("explicit safe sandbox did not supersede local bypass: %q", got)
	}
}

func TestManagedSprintOwnerProfilesResolveWithExplicitUnsafeAuthorization(t *testing.T) {
	fleettest.Ring(t)
	root := t.TempDir()
	for _, tc := range []struct {
		agent string
		tool  string
	}{
		{agent: "claude-opus5", tool: "claude"},
		{agent: "codex-gpt5.6-sol", tool: "codex"},
		{agent: "agy-opus4.6", tool: "agy"},
		{agent: "opencode-kimi-k3", tool: "opencode"},
		{agent: "ycode-gpt5.6-sol", tool: "ycode"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			l, err := ResolveWithCatalog(tc.agent, Options{
				Steer: true, AllowUnsafe: true,
			}, testCatalog(root))
			if err != nil {
				t.Fatalf("managed sprint owner %q did not resolve: %v", tc.agent, err)
			}
			if l.ToolName != tc.tool || !l.Named() {
				t.Fatalf("managed sprint owner %q resolved as %+v", tc.agent, l)
			}
			if len(l.Args) == 0 {
				t.Fatalf("managed sprint owner %q has no steerable argv", tc.agent)
			}
		})
	}
}

func TestResolveCarriesSelectedCredentialNames(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv(UnsafeLaunchEnv, "1")
	l, err := ResolveWithCatalog("ycode:glm-5.2", Options{}, testCatalog(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(l.PreserveEnv, "ZAI_API_KEY") {
		t.Errorf("resolved launch missing selected credential name: names=%v", l.PreserveEnv)
	}
	if slices.Contains(l.PreserveEnv, "OPENAI_API_KEY") {
		t.Errorf("resolved launch widened to unrelated credential: names=%v", l.PreserveEnv)
	}
}

func TestResolveProjectsToolCredentialAliasFromFleetData(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv(UnsafeLaunchEnv, "1")
	l, err := ResolveWithCatalog("opencode:glm-5.3", Options{}, testCatalog(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if got := l.CredentialEnvAliases["ZHIPU_API_KEY"]; !slices.Contains(got, "ZAI_API_KEY") {
		t.Fatalf("OpenCode credential aliases = %v, want ZHIPU_API_KEY sourced from ZAI_API_KEY", l.CredentialEnvAliases)
	}
	if slices.Contains(l.PreserveEnv, "ZAI_API_KEY") {
		t.Fatalf("OpenCode credential should be projected, not expose its source name: %v", l.PreserveEnv)
	}
}

func TestResolveCarriesProviderCredentialForDirectAPIHarness(t *testing.T) {
	t.Setenv(UnsafeLaunchEnv, "1")
	root := t.TempDir()
	cat := fleet.New(fleet.WithRoot(root))
	if err := cat.SaveModel(fleet.Model{
		Name: "frontier", Kind: fleet.ModelKindSubscription, Provider: "openai", UpstreamID: "frontier-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveTool(fleet.Tool{
		Name: "direct", Kind: fleet.ToolKindCLI,
		CLI: fleet.ToolCLI{Launch: fleet.ToolLaunch{
			Exec: "direct --model {model} {prompt}", Credential: fleet.ToolCredentialModelProvider,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "reviewer", Tool: "direct", Model: "frontier"}); err != nil {
		t.Fatal(err)
	}

	l, err := ResolveWithCatalog("reviewer", Options{}, testCatalog(root))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(l.PreserveEnv, "OPENAI_API_KEY") {
		t.Errorf("direct-provider launch missing OPENAI_API_KEY: names=%v", l.PreserveEnv)
	}
	if slices.Contains(l.PreserveEnv, "ANTHROPIC_API_KEY") {
		t.Errorf("direct-provider launch widened to unrelated credential: names=%v", l.PreserveEnv)
	}
}

func TestResolveCarriesWorkspaceBindingAndPreflight(t *testing.T) {
	t.Setenv(UnsafeLaunchEnv, "1")
	root := t.TempDir()
	cat := fleet.New(fleet.WithRoot(root))
	tool := fleet.Tool{
		Name: "runner", Kind: fleet.ToolKindCLI,
		CLI: fleet.ToolCLI{Launch: fleet.ToolLaunch{
			Exec:                   "runner --unsafe --model {model} -p {prompt}",
			WorkspaceArg:           "--project {workspace}",
			WorkspacePreflightExec: "runner --mode plan --model {model} -p {prompt}",
		}},
	}
	if err := cat.SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "worker", Tool: "runner", Model: "fable"}); err != nil {
		t.Fatal(err)
	}
	l, err := ResolveWithCatalog("worker", Options{Workspace: fleet.WorkspaceToken}, testCatalog(root))
	if err != nil {
		t.Fatal(err)
	}
	argv := l.Argv("write source")
	if got := strings.Join(argv, " "); !strings.Contains(got, "runner --project {workspace} --unsafe --model") {
		t.Fatalf("worker argv = %q", got)
	}
	if got := strings.Join(l.WorkspacePreflight, " "); !strings.Contains(got, "runner --project {workspace} --mode plan --model") || !strings.Contains(got, "PWD=<absolute-path>") {
		t.Fatalf("preflight argv = %q", got)
	}
	bound, err := RenderWorkspace(argv, "/tmp/allocated work")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(bound, "\x00"); !strings.Contains(got, "--project\x00/tmp/allocated work\x00--unsafe") {
		t.Fatalf("bound argv = %q", bound)
	}
}

func TestRenderWorkspaceFailsClosedOnEmptyPath(t *testing.T) {
	if _, err := RenderWorkspace([]string{"runner", fleet.WorkspaceToken}, ""); err == nil {
		t.Fatal("empty allocated workspace must be refused")
	}
}

func TestRenderWorkspaceReplacesEmbeddedWorkspaceToken(t *testing.T) {
	got, err := RenderWorkspace([]string{"ycode", "--session-dir", "{workspace}/.git/ycode-sessions"}, "/tmp/allocated")
	if err != nil {
		t.Fatal(err)
	}
	if got[2] != "/tmp/allocated/.git/ycode-sessions" {
		t.Fatalf("embedded workspace = %q", got[2])
	}
}

func TestPrincipalEnvStampsOnlyNamedAgents(t *testing.T) {
	base := []string{"PATH=/bin", "BASHY_AGENT_ID=old"}
	named := PrincipalEnv(base, Launch{Nick: "007", Tool: "claude", ToolName: "claude", ModelName: "fable"})
	if !hasKV(named, "BASHY_PRINCIPAL=dhnt:agent/007") || !hasKV(named, "BASHY_AGENT_BINDING=claude:fable") {
		t.Fatalf("named env = %q", named)
	}
	raw := PrincipalEnv(base, Launch{Nick: "claude:opus", Tool: "claude", ToolName: "claude", ModelName: "opus"})
	if len(raw) != len(base) {
		t.Fatalf("raw binding env = %q", raw)
	}
}

func TestSendControlFrameFallsBackToRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ctl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SendControlFrame(path, "hello\n"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "hello\n" {
		t.Fatalf("control file = %q", b)
	}
}

func hasKV(env []string, want string) bool {
	for _, kv := range env {
		if kv == want {
			return true
		}
	}
	return false
}

// --- per-run ycode store isolation ------------------------------------------

// envHas is a local lookup for the store-isolation tests.
func envHas(env []string, name string) bool {
	prefix := name + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}

// Two different run identities on the same state dir must yield two different
// stores; one identity must be stable across calls (resume reuse).
func TestYcodeDataDirDistinctPerRunAndStablePerResume(t *testing.T) {
	stateDir := t.TempDir()
	l := Launch{ToolName: YcodeToolName}
	parent := []string{"PATH=/usr/bin"}

	d7 := YcodeDataDir(parent, l, stateDir, "7")
	d8 := YcodeDataDir(parent, l, stateDir, "8")
	d7Again := YcodeDataDir(parent, l, stateDir, "7")

	if d7 == "" || d8 == "" {
		t.Fatalf("expected derived dirs, got %q %q", d7, d8)
	}
	if d7 == d8 {
		t.Fatalf("two runs share one store %q — second worker would die on the lock", d7)
	}
	if d7 != d7Again {
		t.Fatalf("resume of run 7 got a different dir: %q then %q — a resume must reuse, not orphan", d7, d7Again)
	}
	if !strings.HasPrefix(d7, stateDir) {
		t.Errorf("store %q not under state dir %q", d7, stateDir)
	}
}

// A non-ycode tool is never injected — the gate is the tool name, not a
// hardcoded agent name, so claude/codex/opencode are untouched.
func TestYcodeDataDirLeavesNonYcodeToolsAlone(t *testing.T) {
	parent := []string{"PATH=/usr/bin"}
	for _, tool := range []string{"claude", "codex", "opencode", "aider", ""} {
		l := Launch{ToolName: tool}
		if got := YcodeDataDir(parent, l, t.TempDir(), "1"); got != "" {
			t.Errorf("tool %q got a ycode data dir %q — non-ycode tools must be untouched", tool, got)
		}
	}
}

// An operator who set YCODE_DATA_DIR or YCODE_HOME already chose deliberately;
// never override it.
func TestYcodeDataDirRespectsOperatorChoice(t *testing.T) {
	l := Launch{ToolName: YcodeToolName}
	stateDir := t.TempDir()

	for _, setEnv := range [][]string{
		{"PATH=/usr/bin", YcodeDataDirEnv + "=/explicit"},
		{"PATH=/usr/bin", YcodeHomeEnv + "=/explicit/home"},
	} {
		if got := YcodeDataDir(setEnv, l, stateDir, "1"); got != "" {
			t.Errorf("operator choice %v was overridden with %q", setEnv, got)
		}
	}
}

// ApplyYcodeDataDir injects exactly one entry, and never duplicates when called
// twice (idempotent on the same env).
func TestApplyYcodeDataDirInjectsOnceAndIsIdempotent(t *testing.T) {
	l := Launch{ToolName: YcodeToolName}
	parent := []string{"PATH=/usr/bin"}
	env := []string{"PATH=/usr/bin"}

	env = ApplyYcodeDataDir(env, parent, l, t.TempDir(), "5")
	if !envHas(env, YcodeDataDirEnv) {
		t.Fatalf("expected %s injected, got %v", YcodeDataDirEnv, env)
	}
	before := len(env)
	env = ApplyYcodeDataDir(env, parent, l, t.TempDir(), "5")
	if len(env) != before {
		t.Fatalf("ApplyYcodeDataDir duplicated the entry: %v", env)
	}
}

// ApplyYcodeDataDir is a no-op for a non-ycode launch and never panics on a
// zero Launch (the nil/bare-tool path).
func TestApplyYcodeDataDirNoOpForNonYcodeAndZeroLaunch(t *testing.T) {
	parent := []string{"PATH=/usr/bin"}
	for _, l := range []Launch{{ToolName: "claude"}, {}} {
		env := ApplyYcodeDataDir([]string{"PATH=/usr/bin"}, parent, l, t.TempDir(), "9")
		if envHas(env, YcodeDataDirEnv) {
			t.Errorf("launch %+v got an unwanted %s", l, YcodeDataDirEnv)
		}
	}
}

// REGISTRATION GATES IDENTITY, NOT EXECUTION — and resolution is the execution
// half, so it refuses nothing here.
//
// This is the codebase's own answer, found by breaking it twice. weave's
// TestUnNicknamedBindingIsNotAPrincipal pins that `aider:opus` LAUNCHES and is
// simply not stamped as a principal: weaveAgentEnv returns the base environment
// unchanged for it. An unregistered binding is a command that cannot be
// addressed, which is the property that actually matters — refusing to run it
// would also break `weave start -- my-own-script`, and weave's own tests say
// rewriting that "would silently change every conductor script".
//
// So RegistrationRefusal lives here as the shared MESSAGE, and the call sites
// that require an identity use it. Resolution does not.
func TestResolutionDoesNotRefuseAnUnregisteredBinding(t *testing.T) {
	root := t.TempDir()
	cat := fleet.New(fleet.WithRoot(root))
	if err := cat.SaveTool(fleet.Tool{
		Name: "codex", Kind: fleet.ToolKindCLI,
		CLI: fleet.ToolCLI{Binary: "codex", Launch: fleet.ToolLaunch{Exec: "codex --model {model} {prompt}"}},
	}); err != nil {
		t.Fatal(err)
	}
	newCat := func() *fleet.Catalog { return fleet.New(fleet.WithRoot(root)) }

	for _, name := range []string{"codex:opus5", "codex"} {
		if _, err := ResolveWithCatalog(name, Options{}, newCat); err != nil {
			if strings.Contains(err.Error(), "not a registered Bashy agent") {
				t.Fatalf("%s was refused at resolution; registration gates identity, "+
					"not execution: %v", name, err)
			}
		}
	}
}

// The message still has to be actionable wherever a caller DOES need it.
func TestRegistrationRefusalNamesTheFixCommand(t *testing.T) {
	err := RegistrationRefusal("codex:opus5")
	for _, want := range []string{"not a registered Bashy agent", "bashy agent add codex:opus5 --tool codex --model opus5"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal missing %q:\n%v", want, err)
		}
	}
	// A bare name has no model half to suggest, so it must not invent one.
	if got := RegistrationRefusal("scout").Error(); !strings.Contains(got, "--model <model>") {
		t.Errorf("a bare name should suggest a placeholder model, got:\n%s", got)
	}
}

// THE MOST SPECIFIC TRUE ERROR WINS. A tool that cannot select a model must
// still say so, rather than being told to register a binding that would still
// not work. A refusal that is true but less specific than the one it displaced
// is a regression in diagnosis even when the verdict is right.
func TestStructuralRefusalOutranksTheRegistrationRefusal(t *testing.T) {
	root := t.TempDir()
	cat := fleet.New(fleet.WithRoot(root))
	if err := cat.SaveTool(fleet.Tool{
		Name: "dumb", Kind: fleet.ToolKindCLI,
		CLI: fleet.ToolCLI{Binary: "dumb", Launch: fleet.ToolLaunch{Exec: "dumb {prompt}"}},
	}); err != nil {
		t.Fatal(err)
	}
	_, err := ResolveWithCatalog("dumb:opus", Options{},
		func() *fleet.Catalog { return fleet.New(fleet.WithRoot(root)) })
	if err == nil {
		t.Fatal("dumb:opus was accepted")
	}
	if !strings.Contains(err.Error(), "cannot select a model") {
		t.Fatalf("the specific diagnosis was displaced by a less specific one:\n%v", err)
	}
}

// Sprint owners use foreman --yolo (steerable); workers use the headless
// recipe. A safe profile is opt-in for either seat, never inferred from role.
func TestCodexManagerAndWorkerWritableRoots(t *testing.T) {
	fleettest.Ring(t)
	root := t.TempDir()
	for _, tc := range []struct {
		name  string
		opt   Options
		grant bool
	}{
		{"manager", Options{Steer: true, AllowUnsafe: true}, false},
		{"worker", Options{}, false},
		{"sandboxed-manager", Options{Steer: true, AllowUnsafe: true, Sandbox: "workspace-write"}, true},
		{"sandboxed-worker", Options{Sandbox: "workspace-write"}, true},
		{"reviewer", Options{ReadOnly: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.opt.Workspace = "/managed/project"
			tc.opt.WritableRoots = []string{"/managed/bashy state", "/managed/bashy state"}
			l, err := ResolveWithCatalog("codex", tc.opt, testCatalog(root))
			if err != nil {
				t.Fatal(err)
			}
			if got := ContainsArgSequence(l.Args, []string{"--add-dir", "/managed/bashy state"}); got != tc.grant {
				t.Fatalf("state grant=%v, want %v; argv=%q", got, tc.grant, l.Args)
			}
			if tc.grant {
				if strings.Count(strings.Join(l.Args, "\x00"), "/managed/bashy state") != 1 {
					t.Fatalf("duplicate grant: %q", l.Args)
				}
				if !ContainsArgSequence(l.Args, []string{"--sandbox", "workspace-write"}) || slices.Contains(l.Args, "--dangerously-bypass-approvals-and-sandbox") {
					t.Fatalf("safe profile lost: %q", l.Args)
				}
				if !strings.Contains(strings.Join(l.Args, " "), "/managed/project/.git") || !slices.Contains(l.Args, "sandbox_workspace_write.network_access=true") {
					t.Fatalf("commit/network grants lost: %q", l.Args)
				}
			} else if !tc.opt.ReadOnly && (!slices.Contains(l.Args, "--dangerously-bypass-approvals-and-sandbox") || slices.Contains(l.Args, "--sandbox")) {
				t.Fatalf("full-access seat restricted: %q", l.Args)
			}
		})
	}
}

// exeName is the executable's registry-facing name: a managed tool resolves
// to its pinned cache path (…/<tool>/<version>/<tool>[.exe]), so tests compare
// the basename, not the string the launcher execs.
func exeName(p string) string {
	return strings.TrimSuffix(filepath.Base(p), ".exe")
}

// A binding's declared effort reaches genie (the ycode tool) as GENIE_EFFORT in
// the launch env — genie has no effort flag — and only for ycode/genie.
func TestResolveYcodeDeclaredEffortExportsGenieEffort(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv(UnsafeLaunchEnv, "1")
	root := t.TempDir()
	cat := fleet.New(fleet.WithRoot(root))
	if err := cat.SaveAgent(fleet.Agent{Name: "genie-hi", Tool: "ycode", Model: "glm-5.3", Effort: "high"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "genie-lo", Tool: "ycode", Model: "glm-5.3"}); err != nil {
		t.Fatal(err)
	}
	l, err := ResolveWithCatalog("genie-hi", Options{}, testCatalog(root))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(l.Env, "GENIE_EFFORT=high") {
		t.Fatalf("env = %q, want GENIE_EFFORT=high", l.Env)
	}
	for _, a := range l.Args {
		if strings.Contains(a, "effort") {
			t.Fatalf("effort leaked into argv: %q", l.Args)
		}
	}
	env := ApplyLaunchEnv([]string{"GENIE_EFFORT=low", "PATH=/bin"}, l)
	if !slices.Contains(env, "GENIE_EFFORT=high") || slices.Contains(env, "GENIE_EFFORT=low") {
		t.Fatalf("applied env = %q", env)
	}
	plain, err := ResolveWithCatalog("genie-lo", Options{}, testCatalog(root))
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range plain.Env {
		if strings.HasPrefix(kv, "GENIE_EFFORT=") {
			t.Fatalf("undeclared effort exported %q", kv)
		}
	}
}

func TestEffortEnvOnlyForGenieTools(t *testing.T) {
	if got := EffortEnv("ycode", "xhigh"); !slices.Equal(got, []string{"GENIE_EFFORT=xhigh"}) {
		t.Fatalf("ycode = %q", got)
	}
	if got := EffortEnv("genie", "low"); !slices.Equal(got, []string{"GENIE_EFFORT=low"}) {
		t.Fatalf("genie = %q", got)
	}
	for _, c := range [][2]string{{"claude", "high"}, {"codex", "high"}, {"ycode", ""}} {
		if got := EffortEnv(c[0], c[1]); got != nil {
			t.Fatalf("EffortEnv(%q,%q) = %q", c[0], c[1], got)
		}
	}
}
