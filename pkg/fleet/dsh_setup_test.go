package fleet

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The dsh seed (graduated from bashy examples/fleet in Sprint 671) launches
// headless and over ACP, takes its model through the launch, and writes
// $DSH_HOME/cordis.patch.yml in its state dir: the llm-pi-ai route for an
// OpenAI-compatible gateway, the deepseek-official route without one.
func TestDshSeedDeclarationAndSetup(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	tool, ok := New(WithRoot(t.TempDir()), WithoutCloudOverlay()).Tool("dsh")
	if !ok {
		t.Fatal("dsh seed missing")
	}
	if tool.IsRetired() {
		t.Fatal("dsh seed is retired")
	}
	if got := tool.CLI.Launch.Exec; got != "dsh --profile headless {prompt}" {
		t.Errorf("exec = %q", got)
	}
	if got := tool.CLI.Launch.ACPExec; got != "dsh --profile acp" {
		t.Errorf("acp_exec = %q", got)
	}
	if got := tool.CLI.Launch.SteerExec; got != "dsh --profile tui" {
		t.Errorf("steer_exec = %q, want dsh --profile tui", got)
	}
	// The TUI opens on its own default model (the setup's agent-default-model
	// patch in {state_dir}); a bound model must not be injected into argv.
	if argv, ok := tool.SteerArgvPrefix("deepseek-v4-pro"); !ok {
		t.Error("dsh is not steerable")
	} else if got := strings.Join(argv, " "); got != "--profile tui" {
		t.Errorf("steer argv = %q, want --profile tui", got)
	}
	if tool.SteerTakesPrompt() {
		t.Error("dsh steer must not take a prompt")
	}
	if !tool.ModelViaLaunch() || !tool.UsesStateDir() {
		t.Errorf("ModelViaLaunch=%v UsesStateDir=%v, want both", tool.ModelViaLaunch(), tool.UsesStateDir())
	}

	run := func(vars LaunchVars) string {
		t.Helper()
		script := tool.SetupScript(vars)
		if out, err := exec.Command(sh, "-e", "-c", script).CombinedOutput(); err != nil {
			t.Fatalf("setup failed: %v\n%s\nscript:\n%s", err, out, script)
		}
		raw, err := os.ReadFile(filepath.Join(vars.StateDir, "cordis.patch.yml"))
		if err != nil {
			t.Fatalf("cordis.patch.yml not written: %v", err)
		}
		var parsed []map[string]any
		if err := yaml.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("cordis.patch.yml is not YAML: %v\n%s", err, raw)
		}
		return string(raw)
	}

	gw := run(LaunchVars{StateDir: filepath.Join(t.TempDir(), "dsh state"), BaseURL: "http://127.0.0.1:11434/v1", Model: "qwen3.5:9b"})
	for _, want := range []string{"llm-pi-ai", "http://127.0.0.1:11434/v1", "qwen3.5:9b"} {
		if !strings.Contains(gw, want) {
			t.Errorf("gateway patch missing %q:\n%s", want, gw)
		}
	}
	native := run(LaunchVars{StateDir: t.TempDir(), Model: "deepseek-v4-pro"})
	for _, want := range []string{"deepseek-official", "deepseek-v4-pro"} {
		if !strings.Contains(native, want) {
			t.Errorf("native patch missing %q:\n%s", want, native)
		}
	}

	// The acp profile's own provider and model win over agent-default-model, so
	// both name the bound model on both routes.
	models := func(patch string) map[string]string {
		t.Helper()
		var entries []struct {
			ID     string
			Config struct{ Provider, Model string }
		}
		if err := yaml.Unmarshal([]byte(patch), &entries); err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, e := range entries {
			got[e.ID] = e.Config.Provider + " " + e.Config.Model
		}
		return got
	}
	for _, id := range []string{"acp", "agent-default-model"} {
		if got := models(gw)[id]; got != "bashy qwen3.5:9b" {
			t.Errorf("gateway %s = %q", id, got)
		}
		if got := models(native)[id]; got != "deepseek-official deepseek-v4-pro" {
			t.Errorf("native %s = %q", id, got)
		}
	}

	// key_env fills both variables with the bound key. With another provider's
	// endpoint that key must not be there for the DeepSeek route to send.
	keys := func(vars LaunchVars) string {
		t.Helper()
		cmd := exec.Command(sh, "-e", "-c", tool.SetupScript(vars)+"\necho \"${OPENAI_API_KEY:-none} ${DEEPSEEK_API_KEY:-none}\"")
		cmd.Env = append(os.Environ(), "OPENAI_API_KEY=bound", "DEEPSEEK_API_KEY=bound")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("setup failed: %v\n%s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := keys(LaunchVars{StateDir: t.TempDir(), BaseURL: "https://llm.example/v1", Model: "m"}); got != "bound none" {
		t.Errorf("gateway keys = %q, want the DeepSeek one removed", got)
	}
	if got := keys(LaunchVars{StateDir: t.TempDir(), Model: "deepseek-v4-pro"}); got != "bound bound" {
		t.Errorf("native keys = %q", got)
	}
}
