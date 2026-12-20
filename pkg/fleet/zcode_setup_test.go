package fleet

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The zcode seed writes its provider config in a setup snippet. SetupScript
// shell-quotes every substituted value, so the snippet must use the tokens as
// shell WORDS — never inside a heredoc or a double-quoted string, where the
// quotes would land literally in the path or the JSON.
func TestZcodeSetupWritesValidProviderConfig(t *testing.T) {
	sh, err := exec.LookPath("bashy")
	if err != nil {
		t.Skip("no bashy for Bash# setup")
	}
	tool, ok := New(WithRoot(t.TempDir()), WithoutCloudOverlay()).Tool("zcode")
	if !ok {
		t.Fatal("zcode seed missing")
	}
	state := filepath.Join(t.TempDir(), "zc state")
	script := tool.SetupScript(LaunchVars{Model: "glm-5.3", BaseURL: "https://api.z.ai/api/coding/paas/v4", StateDir: state})
	cmd := exec.Command(sh, "--bashsharp", "-c", script)
	cmd.Env = append(os.Environ(), "ZCODE_API_KEY=k-123")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("setup failed: %v\n%s\nscript:\n%s", err, out, script)
	}
	raw, err := os.ReadFile(filepath.Join(state, "provider_config.json"))
	if err != nil {
		t.Fatalf("provider config not written where the launch env points: %v\nscript:\n%s", err, script)
	}
	var cfg struct {
		SchemaVersion int
		Config        struct {
			DefaultModelSelection struct{ ProviderID, ModelID string }
			ProviderConfigRules   struct {
				ProviderRules []struct {
					ProviderID string
					Config     struct {
						API              struct{ BaseURL string }
						Access           struct{ APIKey string }
						PersonalModelIDs []string
					}
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	rules := cfg.Config.ProviderConfigRules.ProviderRules
	selection := cfg.Config.DefaultModelSelection
	if cfg.SchemaVersion != 1 || len(rules) != 1 || selection.ProviderID != rules[0].ProviderID || selection.ModelID != "glm-5.3" {
		t.Fatal("wrong personal provider or default model")
	}
	c := rules[0].Config
	if c.API.BaseURL != "https://api.z.ai/api/coding/paas/v4" || c.Access.APIKey != "k-123" || strings.Join(c.PersonalModelIDs, ",") != "glm-5.3,glm-5.3-flash,glm-5.4" {
		t.Fatal("wrong endpoint, fixture credential or GLM choices")
	}
}

// The steerable launch opens zcode's interactive TUI on its own default
// model: no -p/{prompt} one-shot and no {model} (zcode has no --model flag;
// the setup's provider config in {state_dir} supplies the model).
func TestZcodeSeedSteerExec(t *testing.T) {
	tool, ok := New(WithRoot(t.TempDir()), WithoutCloudOverlay()).Tool("zcode")
	if !ok {
		t.Fatal("zcode seed missing")
	}
	if got := tool.CLI.Launch.SteerExec; got != "zcode --mode yolo --no-color" {
		t.Errorf("steer_exec = %q, want zcode --mode yolo --no-color", got)
	}
	argv, ok := tool.SteerArgvPrefix("glm-5.3")
	if !ok {
		t.Fatal("zcode is not steerable")
	}
	if got := strings.Join(argv, " "); got != "--mode yolo --no-color" {
		t.Errorf("steer argv = %q, want --mode yolo --no-color (bound model must not be injected)", got)
	}
	if tool.SteerTakesPrompt() {
		t.Error("zcode steer must not take a prompt")
	}
}
