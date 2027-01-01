package agentpty

import (
	"strings"
	"testing"
)

// Screens really seen from the fleet tools, copied from the gate tests
// (gate_quote_test.go, hold_test.go, dialog_test.go) with paths replaced:
// claude login/trust, codex login, gemini sign-in for agy, and the
// approval menu muse/claude show mid-turn. No personal content.
func TestParseWaitRealScreens(t *testing.T) {
	// A sign-in choice is a sign-in here, never a choice to click: its
	// labels and keys must not travel to the chat at all.
	for name, screen := range map[string]string{
		"claude login": " Claude Code can be used with your Claude subscription or billed based on API usage.\n\n Select login method:\n\n ❯ 1. Claude account with subscription · Pro, Max, Team, or Enterprise\n\n   2. Anthropic Console account · API usage billing\n\n   3. 3rd-party platform · Bedrock\n",
		"codex login":  "  Welcome to Codex\n\n  Sign in with ChatGPT to use Codex as part of your paid plan\n  or connect an API key for usage-based billing\n\n> 1. Sign in with ChatGPT\n     Usage included with Plus, Pro\n\n  2. Sign in with Device Code\n     Sign in from another device\n\n  3. Provide your own API key\n     Pay for what you use\n\n  Press enter to continue",
		"gemini auth":  "╭───╮\n│ How would you like to authenticate for this project? │\n│ │\n│ ● 1. Login with Google │\n│ 2. Use Gemini API Key │\n│ 3. Vertex AI │\n│ │\n│ (Use Enter to select) │\n╰───╯",
		"api key":      "Enter your API key:",
		"password":     "│ Unauthorized │\n│ Password: │",
		"device":       "To authenticate, visit https://example.invalid/device and enter the code ABCD-1234",
	} {
		p, ok := ParseWait(screen)
		if !ok || p.Kind != WaitKindSignIn || !p.Sensitive || p.Question != "" || len(p.Choices) != 0 {
			t.Errorf("%s: ParseWait = %+v ok=%v, want a bare sign-in with no question or choices", name, p, ok)
		}
	}
	// Trust is already cleared by the trust tap; it is not a wait.
	if _, ok := ParseWait(" Accessing workspace:\n\n /tmp/x\n\n Quick safety check: Is this a project you created or one you trust?\n\n ❯ 1. Yes, I trust this folder\n   2. No, exit\n\n Enter to confirm · Esc to cancel"); ok {
		t.Error("trust prompt parsed as a wait; the trust tap already answers it")
	}
	// A permission menu is shown as text and never answered from chat.
	p, ok := ParseWait("Do you want to run this command?\n❯ 1. Allow once\n  2. Always allow\n  3. No\n")
	if !ok || p.Kind != WaitKindPermission || !p.Permission || !strings.Contains(p.Question, "run this command") {
		t.Fatalf("approval: ParseWait = %+v ok=%v, want a permission wait with its question", p, ok)
	}
}

func TestParseWaitChoiceYesNoFree(t *testing.T) {
	p, ok := ParseWait("Choose a model:\n❯ 1. Alpha\n  2. Beta\n  3. Gamma\n")
	if !ok || p.Kind != WaitKindChoice || p.Question != "Choose a model:" || len(p.Choices) != 3 || p.Choices[1].Label != "Beta" {
		t.Fatalf("choice: %+v ok=%v", p, ok)
	}
	p, ok = ParseWait("Do you want to proceed?\n❯ 1. Yes\n  2. No\n")
	if !ok || p.Kind != WaitKindYesNo || len(p.Choices) != 2 {
		t.Fatalf("menu yes/no: %+v ok=%v", p, ok)
	}
	p, ok = ParseWait("Continue with this plan? (y/n) ")
	if !ok || p.Kind != WaitKindYesNo || p.Question != "Continue with this plan?" {
		t.Fatalf("inline yes/no: %+v ok=%v", p, ok)
	}
	p, ok = ParseWait("How should I name the new file?\n> ")
	if !ok || p.Kind != WaitKindFree || p.Question != "How should I name the new file?" {
		t.Fatalf("free: %+v ok=%v", p, ok)
	}
	// Bullet menus also have labels.
	p, ok = ParseWait("Pick a theme:\n❯ - dark\n  - light\n")
	if !ok || len(p.Choices) != 2 {
		t.Fatalf("bullets: %+v ok=%v", p, ok)
	}
}

func TestParseWaitIgnoresQuotedAndIdleScreens(t *testing.T) {
	for name, screen := range map[string]string{
		// Prompt-shaped text the agent printed, with the live composer
		// below it: nothing at the bottom is waiting.
		"quoted in file": "Choose a model:\n❯ 1. Alpha\n  2. Beta\n\n❯ ask anything\n? for shortcuts\n",
		"fenced quote":   "Tool output:\n```text\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n```\n❯ ask anything\n",
		"numbered prose": "Steps:\n1. first\n2. second\n",
		"idle composer":  "❯ ask anything\n? for shortcuts\n",
		"working":        "Working (12s • esc to interrupt)\n",
		"empty":          "",
	} {
		if p, ok := ParseWait(screen); ok {
			t.Errorf("%s: ParseWait = %+v, want no wait", name, p)
		}
	}
	// A prompt still at the bottom under fresh prose above it parses.
	p, ok := ParseWait("All done with step one.\n\nChoose a model:\n❯ 1. Alpha\n  2. Beta\n")
	if !ok || p.Kind != WaitKindChoice {
		t.Errorf("bottom prompt under prose: %+v ok=%v", p, ok)
	}
}

func TestWaitFingerprintTracksThePrompt(t *testing.T) {
	a, _ := ParseWait("Choose a model:\n❯ 1. Alpha\n  2. Beta\n")
	b, _ := ParseWait("Choose a model:\n❯ 1. Alpha\n  2. Gamma\n")
	if a.Fingerprint() == "" || a.Fingerprint() == b.Fingerprint() {
		t.Error("fingerprints must differ when the choices differ")
	}
	if WaitScreenKey("one") == WaitScreenKey("two") {
		t.Error("screen keys must differ for different screens")
	}
}

// Synthetic progress examples, not captured vendor screens. A still heading
// must not become a request for the person merely because it ends in a colon.
func TestParseWaitColonProgressIsNotAQuestion(t *testing.T) {
	for _, screen := range []string{
		"Next steps:\n",
		"Checking files:\n❯ \n",
		"Checking files:\n> \n",
		"Checking files:\n│ │\n› \n",
		"Next steps:\n• Inspect the files\n➤ \n",
	} {
		if p, ok := ParseWait(WaitScreen(screen, 100, 30)); ok {
			t.Errorf("progress %q classified as %+v", screen, p)
		}
	}
	for _, screen := range []string{"Which file should I use?\n> \n", "Which file should I use?\n"} {
		if p, ok := ParseWait(screen); !ok || p.Kind != WaitKindFree {
			t.Errorf("question %q: %+v, %t", screen, p, ok)
		}
	}
	if p, ok := ParseWait("Password:\n> \n"); !ok || p.Kind != WaitKindSignIn || !p.Sensitive {
		t.Errorf("credential field must remain sensitive: %+v, %t", p, ok)
	}
	if p, ok := ParseWait("Pick a theme:\n❯ 1. Dark\n  2. Light\n"); !ok || p.Kind != WaitKindChoice {
		t.Errorf("structured colon menu must remain a choice: %+v, %t", p, ok)
	}
}

func TestWaitClaudeBashPermission(t *testing.T) {
	const screen = "Bash command\n  rm -rf \"$VARIABLE\"\n  Remove scratch folder\nDo you want to proceed?\n❯ 1. Yes\n  2. Yes, and don’t ask again for this command\n  3. No\nEsc to cancel · Tab to amend · ctrl+e to explain\n"
	p, ok := ParseWait(screen)
	if !ok || p.Kind != WaitKindPermission || !p.Permission || p.Question != "Do you want to proceed?" {
		t.Fatalf("permission = %+v, ok=%v", p, ok)
	}
	if _, ok := ParseWait(screen + "❯ ask anything\n? for shortcuts\n"); ok {
		t.Fatal("old prompt above composer")
	}
}

func TestWaitSecretsNeverFree(t *testing.T) {
	for _, screen := range []string{
		"Enter passphrase for key 'id_ed25519':", "Passphrase:", "Token:", "Enter your token:", "Enter PIN:",
		"OTP:", "Enter your 2FA code:", "Authentication code:", "Secret key:", "Password for user:", "Paste your key here:", "Password",
	} {
		if p, ok := ParseWait(screen); ok && p.Kind != WaitKindSignIn {
			t.Errorf("%q: kind=%s question=%q", screen, p.Kind, p.Question)
		}
	}
}
