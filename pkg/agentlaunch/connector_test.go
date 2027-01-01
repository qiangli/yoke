package agentlaunch

import (
	"slices"
	"testing"
)

func TestConnectorOffSwitchesBelongToSingleCatalog(t *testing.T) {
	codexSpec, ok := ConnectorOff("codex")
	if !ok || !slices.Equal(codexSpec.Args, []string{"--disable", "apps"}) || len(codexSpec.Env) != 0 {
		t.Fatalf("codex spec = %+v ok=%v", codexSpec, ok)
	}
	claudeSpec, ok := ConnectorOff("claude")
	if !ok || len(claudeSpec.Args) != 0 || !slices.Equal(claudeSpec.Env, []string{"ENABLE_CLAUDEAI_MCP_SERVERS=false"}) {
		t.Fatalf("claude spec = %+v ok=%v", claudeSpec, ok)
	}
	for _, tool := range []string{"agy", "opencode", "muse"} {
		if spec, ok := ConnectorOff(tool); ok || len(spec.Args) != 0 || len(spec.Env) != 0 {
			t.Fatalf("%s unexpectedly declares account connector switch: %+v", tool, spec)
		}
	}
}

func TestResolveAppliesConnectorOffOnlyForHeadlessDisableConnectors(t *testing.T) {
	cat := testCatalog(t.TempDir())
	t.Setenv(UnsafeLaunchEnv, "1")

	// Default Resolve leaves connectors untouched unless DisableConnectors is set.
	codexDefault, err := ResolveWithCatalog("codex", Options{DryRun: true}, cat)
	if err != nil {
		t.Fatal(err)
	}
	if ContainsArgSequence(codexDefault.Args, []string{"--disable", "apps"}) {
		t.Fatalf("default codex launch disabled apps unexpectedly: %q", codexDefault.Args)
	}

	// Headless one-shot with DisableConnectors gets --disable apps right after exec, once.
	codexOff, err := ResolveWithCatalog("codex", Options{DryRun: true, DisableConnectors: true}, cat)
	if err != nil {
		t.Fatal(err)
	}
	if len(codexOff.Args) < 3 || codexOff.Args[0] != "exec" || codexOff.Args[1] != "--disable" || codexOff.Args[2] != "apps" {
		t.Fatalf("codex off args = %q, want exec --disable apps ...", codexOff.Args)
	}
	if got := ApplyConnectorOffArgs("codex", codexOff.Args); !slices.Equal(got, codexOff.Args) {
		t.Fatalf("ApplyConnectorOffArgs duplicated switch: %q", got)
	}

	// Steer (interactive) and ACP never get the one-shot off switch.
	for _, opt := range []Options{
		{DryRun: true, Steer: true, Attended: true, DisableConnectors: true},
		{DryRun: true, ACP: true, DisableConnectors: true},
	} {
		l, err := ResolveWithCatalog("codex", opt, cat)
		if err != nil {
			t.Fatal(err)
		}
		if ContainsArgSequence(l.Args, []string{"--disable", "apps"}) {
			t.Fatalf("non-oneshot codex launch (%+v) disabled apps: %q", opt, l.Args)
		}
	}

	// Claude headless one-shot with DisableConnectors gets ENABLE_CLAUDEAI_MCP_SERVERS=false.
	claudeOff, err := ResolveWithCatalog("claude", Options{DryRun: true, DisableConnectors: true}, cat)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(claudeOff.Env, "ENABLE_CLAUDEAI_MCP_SERVERS=false") {
		t.Fatalf("claude off env = %q, missing ENABLE_CLAUDEAI_MCP_SERVERS=false", claudeOff.Env)
	}

	claudeSteer, err := ResolveWithCatalog("claude", Options{DryRun: true, Steer: true, Attended: true, DisableConnectors: true}, cat)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(claudeSteer.Env, "ENABLE_CLAUDEAI_MCP_SERVERS=false") {
		t.Fatalf("interactive claude launch disabled connectors: %q", claudeSteer.Env)
	}
}
