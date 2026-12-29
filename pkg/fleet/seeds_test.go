package fleet

import (
	"slices"
	"testing"

	"github.com/qiangli/yoke/pkg/assetring"
)

// The embedded ring ships SEEDS: a default model + agent roster with band
// pegs, resolvable with nothing mounted above it. This is what a process that
// does not inherit the operator's shell exports — a headless worker, a daemon,
// a fresh host — routes on; before the seeds it saw an empty fleet and every
// band picker failed closed. TestMain strips the ring env, so only the
// compiled-in baseline is under test here.
func TestEmbeddedSeedsResolve(t *testing.T) {
	c := New(WithRoot(t.TempDir()), WithoutCloudOverlay())

	models, errs := c.Models()
	if len(errs) != 0 {
		t.Fatalf("seed models parse: %v", errs)
	}
	if len(models) < 48 {
		t.Fatalf("seed models = %d, want >= 48", len(models))
	}
	for _, m := range models {
		if m.Ring != assetring.RingEmbedded {
			t.Errorf("model %q ring = %v, want embedded", m.Name, m.Ring)
		}
		if m.Band < 1 || m.Band > MaxBand {
			t.Errorf("model %q band = %d, want 1..%d — an unpegged seed cannot be routed", m.Name, m.Band, MaxBand)
		}
	}

	agents, errs := c.Agents()
	if len(errs) != 0 {
		t.Fatalf("seed agents parse: %v", errs)
	}
	if len(agents) < 66 {
		t.Fatalf("seed agents = %d, want >= 66", len(agents))
	}
	for _, a := range agents {
		if _, _, _, err := c.Binding(a.Name); err != nil {
			t.Errorf("seed agent %q does not resolve against the embedded ring alone: %v", a.Name, err)
		}
	}

	// The family aliases are derived at load (highest version wins, a tie
	// fails closed); every family the seeds ship must resolve to one model.
	for _, alias := range []string{"opus", "sonnet", "haiku", "fable", "gpt", "gemini", "gemini-flash", "deepseek", "glm", "kimi"} {
		if _, ok := c.Model(alias); !ok {
			t.Errorf("family alias %q does not resolve — a seed family is missing or its versions tie", alias)
		}
	}
}

// Sprint #328 story #1195: the two-season peg expiry runs on model.band_season,
// so every embedded peg must carry its season. A peg with no season is
// unclocked: it holds forever and never expires once an operator advances
// ladder.yaml.
func TestEmbeddedPegsCarryASeason(t *testing.T) {
	c := New(WithRoot(t.TempDir()), WithoutCloudOverlay())

	models, errs := c.Models()
	if len(errs) != 0 {
		t.Fatalf("seed models parse: %v", errs)
	}
	for _, m := range models {
		if m.Band > 0 && m.BandSeason <= 0 {
			t.Errorf("model %q band L%d has no band_season — an unclocked peg never expires", m.Name, m.Band)
		}
	}
}

// BASHY_FLEET_SEEDS=off drops the seeded roster and third-party tool
// contracts; only first-party builtin tools (ycode/genie) stay mechanism.
func TestSeedsSwitchDropsThirdPartyTools(t *testing.T) {
	// Seeds on: full baseline set is present.
	cOn := New(WithRoot(t.TempDir()), WithoutCloudOverlay())
	toolsOn, errs := cOn.Tools(true)
	if len(errs) != 0 || len(toolsOn) == 0 {
		t.Fatalf("seeds on: tools parse error: %v", errs)
	}
	if len(toolsOn) < 10 {
		t.Fatalf("seeds on: tools = %d, want >= 10", len(toolsOn))
	}

	// Seeds off: models and agents are dropped; Tools() contains only ycode.
	t.Setenv(SeedsEnv, "off")
	cOff := New(WithRoot(t.TempDir()), WithoutCloudOverlay())
	if models, _ := cOff.Models(); len(models) != 0 {
		t.Fatalf("seeds off: models = %d, want 0", len(models))
	}
	if agents, _ := cOff.Agents(); len(agents) != 0 {
		t.Fatalf("seeds off: agents = %d, want 0", len(agents))
	}
	toolsOff, errs := cOff.Tools(true)
	if len(errs) != 0 {
		t.Fatalf("seeds off: tools errs %v", errs)
	}
	// offers (Sprint 739) is first-party mechanism too: the hidden tool that
	// runs offered registered commands on the door, so it survives seeds off.
	if len(toolsOff) != 2 || toolsOff[0].Name != "offers" || toolsOff[1].Name != "ycode" {
		t.Fatalf("seeds off: tools = %v, want only [offers ycode]", toolsOff)
	}
	// Tools(false) should also return only the first-party tools.
	cliTools, errs := cOff.Tools(false)
	if len(errs) != 0 || len(cliTools) != 2 || cliTools[0].Name != "offers" || cliTools[1].Name != "ycode" {
		t.Fatalf("seeds off: cli tools = %v, want only [offers ycode]", cliTools)
	}
	// Tool("ycode") and Tool("genie") resolve; third-party tools do not.
	if _, ok := cOff.Tool("ycode"); !ok {
		t.Errorf("seeds off: Tool(ycode) does not resolve")
	}
	if _, ok := cOff.Tool("genie"); !ok {
		t.Errorf("seeds off: Tool(genie) alias does not resolve")
	}
	if _, ok := cOff.Tool("claude"); ok {
		t.Errorf("seeds off: Tool(claude) should not resolve")
	}
}

// RULE: each tool's native default model/subscription launch must render
// byte-identical argv/env before and after your change. Pins ycode.
func TestYcodeNativeLaunchContractPinned(t *testing.T) {
	c := New(WithRoot(t.TempDir()), WithoutCloudOverlay())
	tool, ok := c.Tool("ycode")
	if !ok {
		t.Fatal("ycode tool not found")
	}
	if !tool.Builtin {
		t.Error("ycode must have Builtin=true")
	}
	if got := tool.CLI.Binary; got != "bashy" {
		t.Errorf("binary = %q, want bashy", got)
	}
	if got := tool.CLI.Launch.Exec; got != "bashy genie -m {model} {prompt}" {
		t.Errorf("exec = %q, want bashy genie -m {model} {prompt}", got)
	}
	if got := tool.CLI.Launch.SteerExec; got != "bashy ycode -m {model}" {
		t.Errorf("steer_exec = %q, want bashy ycode -m {model}", got)
	}
	if got := tool.CLI.Launch.ACPExec; got != "bashy ycode acp -m {model}" {
		t.Errorf("acp_exec = %q, want bashy ycode acp -m {model}", got)
	}
	if got := tool.CLI.Launch.PromptPosition; got != "last" {
		t.Errorf("prompt_position = %q, want last", got)
	}
	if !tool.CLI.Launch.SupportsSay || !tool.CLI.Launch.SupportsGracefulQuit {
		t.Errorf("supports_say=%v, supports_graceful_quit=%v, want true",
			tool.CLI.Launch.SupportsSay, tool.CLI.Launch.SupportsGracefulQuit)
	}
}

// Sprint #328 story #1220: the current roster ships as seeds, not as local
// recipes an operator must hand-copy onto every host. Each row pins the
// binding (tool:model) and the id the TOOL is handed — the opencode ids are
// opencode's own `provider/model` spelling (`opencode models zai-coding-plan`,
// opencode 1.18.30), because a bare `glm-5.3` is a dead binding there.
func TestEmbeddedSeedsCurrentRoster(t *testing.T) {
	c := New(WithRoot(t.TempDir()), WithoutCloudOverlay())

	// The id is a property of the tool, so it lives on the model, not on an
	// agent: any opencode binding of these models must be handed it.
	for name, want := range map[string]string{
		"glm-5.3":       "zai-coding-plan/glm-5.3",
		"glm-5.3-flash": "zai-coding-plan/glm-5.3-flash",
	} {
		if m, ok := c.Model(name); !ok {
			t.Errorf("model %q is not seeded", name)
		} else if got := m.TargetFor("opencode"); got != want {
			t.Errorf("model %q: opencode is handed %q, want %q", name, got, want)
		}
	}

	for _, tc := range []struct {
		agent, tool, model, target string
	}{
		// The current Claude/Codex/Agy/Muse agents were seeded earlier; they
		// are pinned here so the roster cannot silently lose one.
		{"claude-opus5.5", "claude", "opus5.5", ""},
		{"claude-sonnet5.5", "claude", "sonnet5.5", ""},
		{"claude-fable5.1", "claude", "fable5.1", ""},
		{"claude-opus5", "claude", "opus5", ""},
		{"codex-gpt6-astra", "codex", "gpt6-astra", ""},
		{"codex-gpt6-sol", "codex", "gpt6-sol", ""},
		{"codex-gpt6-luna", "codex", "gpt6-luna", ""},
		{"agy-gemini3.8-flash", "agy", "gemini3.8-flash", ""},
		{"muse-spark1.3", "muse", "muse-spark1.3", ""},
		{"muse-wonder", "muse", "muse-wonder", ""},
		{"muse-wonder-full", "muse", "muse-wonder-full", ""},
		{"muse-ember", "muse", "muse-ember", ""},

		{"opencode-glm-5.3", "opencode", "glm-5.3", "zai-coding-plan/glm-5.3"},
		{"opencode-glm-5.3-flash", "opencode", "glm-5.3-flash", "zai-coding-plan/glm-5.3-flash"},
		{"ycode-glm-5.3", "ycode", "glm-5.3", "glm-5.3"},
		{"ycode-glm-5.3-flash", "ycode", "glm-5.3-flash", "glm-5.3-flash"},
		{"ycode-glm-5.4", "ycode", "glm-5.4", "glm-5.4"},
		{"ycode-deepseek-v4-pro", "ycode", "deepseek-v4-pro", "deepseek-v4-pro"},
		{"zcode-glm-5.3", "zcode", "glm-5.3", "glm-5.3"},
		{"zcode-glm-5.4", "zcode", "glm-5.4", "glm-5.4"},
	} {
		a, tool, m, err := c.Binding(tc.agent)
		if err != nil {
			t.Errorf("seed agent %q: %v", tc.agent, err)
			continue
		}
		if a.Ring != assetring.RingEmbedded {
			t.Errorf("agent %q ring = %v, want embedded", tc.agent, a.Ring)
		}
		if tool.Name != tc.tool || m.Name != tc.model {
			t.Errorf("agent %q binding = %s:%s, want %s:%s", tc.agent, tool.Name, m.Name, tc.tool, tc.model)
		}
		if tc.target != "" {
			if got := m.TargetFor(tool.Name); got != tc.target {
				t.Errorf("agent %q: %s is handed %q, want %q", tc.agent, tool.Name, got, tc.target)
			}
		}
	}
}

// S584 B1: AWS Bedrock as an OPT-IN provider, data only. The seeds carry the
// route's provider/key/endpoint spelling and the per-tool model ids; native
// subscription models and agents are untouched by them (the native-launch
// byte-identity is pinned in pkg/agentlaunch). A bedrock model is a ROUTE,
// not a family member — none may capture a floating family alias.
func TestEmbeddedSeedsBedrockProvider(t *testing.T) {
	c := New(WithRoot(t.TempDir()), WithoutCloudOverlay())

	const bedrockURL = "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1"
	for name, wantIDs := range map[string]map[string]string{
		"bedrock-opus4.8":  {"claude": "us.anthropic.claude-opus-4-8"},
		"bedrock-gpt6-sol": {"codex": "openai.gpt-6-sol"},
		"bedrock-glm-5":    {"opencode": "amazon-bedrock/zai.glm-5", "zcode": "zai.glm-5"},
	} {
		m, ok := c.Model(name)
		if !ok {
			t.Errorf("bedrock model %q is not seeded", name)
			continue
		}
		if m.Provider != "aws-bedrock" || m.Kind != ModelKindAPI || m.APIKeyRef != "aws-bedrock" {
			t.Errorf("model %q = provider %q kind %q api_key_ref %q, want aws-bedrock/api/aws-bedrock",
				name, m.Provider, m.Kind, m.APIKeyRef)
		}
		if a, ok := c.Agent("zero-" + name); !ok || a.Tool != "zero-ycode" || a.Model != name {
			t.Errorf("zero passthrough for %q = %+v, found %v", name, a, ok)
		}
		if m.BaseURL != bedrockURL {
			t.Errorf("model %q base_url = %q, want %q", name, m.BaseURL, bedrockURL)
		}
		if m.Family != "" {
			t.Errorf("model %q family = %q — a provider route must not capture a floating family alias", name, m.Family)
		}
		if m.Plan != "" {
			t.Errorf("model %q is metered but names plan %q", name, m.Plan)
		}
		for tool, id := range wantIDs {
			if got := m.TargetFor(tool); got != id {
				t.Errorf("model %q: %s is handed %q, want %q", name, tool, got, id)
			}
		}
	}

	// The claude route's two env switches live on the model, so they ride the
	// binding and never the tool: a native claude launch never sees them.
	if m, _ := c.Model("bedrock-opus4.8"); !slices.Equal(m.Env, []string{"CLAUDE_CODE_USE_BEDROCK=1", "AWS_REGION=us-east-1"}) {
		t.Errorf("bedrock-opus4.8 env = %q, want the Claude Code Bedrock switches", m.Env)
	}
	for _, name := range []string{"bedrock-gpt6-sol", "bedrock-glm-5"} {
		if m, _ := c.Model(name); len(m.Env) != 0 {
			t.Errorf("model %q env = %q, want none", name, m.Env)
		}
	}

	// Every bedrock agent resolves against the embedded ring alone.
	for _, name := range []string{
		"claude-bedrock-opus4.8", "codex-bedrock-gpt6-sol",
		"opencode-bedrock-glm-5", "zcode-bedrock-glm-5", "ycode-bedrock-glm-5",
	} {
		if _, _, _, err := c.Binding(name); err != nil {
			t.Errorf("bedrock agent %q does not resolve: %v", name, err)
		}
	}

	// The bearer projection is spelled per tool: claude/codex/opencode take
	// AWS_BEARER_TOKEN_BEDROCK; zcode projects through its ZCODE_API_KEY
	// key_env; muse serves only Meta's endpoint and declares no bedrock name.
	for tool, target := range map[string]string{
		"claude":   "AWS_BEARER_TOKEN_BEDROCK",
		"codex":    "AWS_BEARER_TOKEN_BEDROCK",
		"opencode": "AWS_BEARER_TOKEN_BEDROCK",
	} {
		tl, ok := c.Tool(tool)
		if !ok {
			t.Fatalf("tool %q missing", tool)
		}
		if got := tl.CLI.Launch.CredentialEnv["aws-bedrock"]; got != target {
			t.Errorf("tool %q credential_env[aws-bedrock] = %q, want %q", tool, got, target)
		}
	}
	zcode, ok := c.Tool("zcode")
	if !ok {
		t.Fatal("tool zcode missing")
	}
	if _, declared := zcode.CLI.Launch.CredentialEnv["aws-bedrock"]; declared {
		t.Error("zcode must keep projecting through key_env ZCODE_API_KEY, not credential_env")
	}
	if !slices.Contains(zcode.CLI.Launch.KeyEnv, "ZCODE_API_KEY") {
		t.Error("zcode key_env lost ZCODE_API_KEY")
	}
	if muse, ok := c.Tool("muse"); ok {
		if _, declared := muse.CLI.Launch.CredentialEnv["aws-bedrock"]; declared {
			t.Error("muse serves only Meta's endpoint and must declare no bedrock credential")
		}
	}
}

// The cligw model door is a stable loopback (127.0.0.1:24556); each door
// model is an openai-compat endpoint on a sticky per-agent session, keyed by
// the bashy-llm owner token. These were local recipes; seeding them must
// keep their semantics exactly — a door model that is not openai-compat on
// the loopback is a different binding wearing the same name.
func TestEmbeddedSeedsDoorModels(t *testing.T) {
	c := New(WithRoot(t.TempDir()), WithoutCloudOverlay())

	for _, tc := range []struct{ name, sticky, upstream string }{
		{"door-codex-gpt-5.5", "genie-gpt-5.5", "codex-gpt-5.5"},
		{"door-claude-opus5", "genie-opus5", "claude-opus5"},
		{"door-agy-gemini3.8-flash", "genie-gemini3.8-flash", "agy-gemini3.8-flash"},
		{"door-muse-spark1.3", "genie-muse-spark1.3", "muse-spark1.3"},
	} {
		m, ok := c.Model(tc.name)
		if !ok {
			t.Errorf("door model %q is not seeded", tc.name)
			continue
		}
		if m.Name != tc.name || m.Ring != assetring.RingEmbedded {
			t.Errorf("door model %q resolved to %q ring %v, want itself, embedded", tc.name, m.Name, m.Ring)
		}
		wantURL := "http://127.0.0.1:24556/sticky/" + tc.sticky + "/v1"
		if m.Provider != "openai-compat" || m.BaseURL != wantURL || m.APIKeyRef != "bashy-llm" {
			t.Errorf("door model %q = provider %q base_url %q api_key_ref %q, want openai-compat %q bashy-llm",
				tc.name, m.Provider, m.BaseURL, m.APIKeyRef, wantURL)
		}
		if m.Kind != "api" || m.Source != ModelSourceCloud || m.BillingMode() != "flat_then_metered" {
			t.Errorf("door model %q = kind %q source %q billing %q, want api cloud flat_then_metered",
				tc.name, m.Kind, m.Source, m.BillingMode())
		}
		if m.UpstreamID != tc.upstream || m.TargetFor("genie") != tc.name {
			t.Errorf("door model %q = upstream %q genie id %q, want %q / %q",
				tc.name, m.UpstreamID, m.TargetFor("genie"), tc.upstream, tc.name)
		}
		// A door model proxies a family member; it must not capture that
		// family's floating alias (`opus`, `gpt`, ...).
		if m.Family != "" {
			t.Errorf("door model %q family = %q, want none", tc.name, m.Family)
		}
	}
}
