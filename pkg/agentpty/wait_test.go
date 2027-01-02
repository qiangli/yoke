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
		p, ok := ParseWait(screen)
		if !ok || p.Kind != WaitKindSignIn || !p.Sensitive || p.Question != "" || len(p.Choices) != 0 {
			t.Errorf("%q: got %+v ok=%v, want WaitKindSignIn with Sensitive=true and empty text", screen, p, ok)
		}
	}
}

func TestParseWaitCredentialCounterExamples(t *testing.T) {
	for _, screen := range []string{
		// Linux/custom sudo
		"[sudo] password for user:",
		"sudo password:",
		// OpenSSH password/PAM
		"user@host's password:",
		"(user@host) Password:",
		"(user@host) Verification code:",
		// ssh-keygen passphrases
		"Enter passphrase (empty for no passphrase):",
		"Enter same passphrase again:",
		// Defaults before colon
		"API key [none]:",
		"Password (default: none):",
		// Masked or default input row >= 4 chars
		"Password:\n> ****",
		"Token:\n> default-token",
		// Provider-qualified API keys
		"OpenAI API key:",
		"Enter Anthropic API key:",
		// Paste-key and qualified verification-code prompts
		"Paste your key here:",
		"Enter the code from your authenticator app:",
		"Enter 6-digit verification code:",
		// Baseline credential shapes
		"Password: ****",
		"Password for example:",
		"Enter current password:",
		"Password:",
		"Enter your password:\n>",
		"Paste code here if prompted\n>\nesc to cancel",
		"One-time code:\n>",
		"PIN:\n>",
		"Enter your authentication code:\n>",
		"Login\nOpening browser to sign in…\nesc to cancel",
	} {
		p, ok := ParseWait(screen)
		if !ok || p.Kind != WaitKindSignIn || !p.Sensitive || p.Question != "" || len(p.Choices) != 0 {
			t.Errorf("counterexample %q: got %+v ok=%v, want WaitKindSignIn Sensitive=true without text", screen, p, ok)
		}
	}
	// Discrepancy with 443b1e05: Git HTTPS username ("Username for 'https://example.invalid':")
	// is not matched by sensitiveWaitRow or VisibleDialogGate; verify it never becomes a free/choice/yesno wait.
	if p, ok := ParseWait("Username for 'https://example.invalid':"); ok && p.Kind != WaitKindSignIn {
		t.Errorf("git username leaked as non-signin wait: %+v", p)
	}
}

func TestParseWaitSensitiveQuestionYesNoChoiceNeverLeak(t *testing.T) {
	for _, screen := range []string{
		"Enter your OpenAI API key? SYNTH-KEY-111",
		"What is your sudo password? SYNTH-SUDO-222",
		"Password [default: SYNTH-DEF-333]?\n>",
		"Use API key SYNTH-TOKEN-444?\n>",
		"Enter your API key SYNTH-MULTI-555?\nline two\nline three\n>",
		"Save password SYNTH-YN-666? (y/n)",
		"Save password SYNTH-YN-777?\n(y/n)",
		"Choose your API key SYNTH-MENU-888:\n❯ 1. Option Alpha\n  2. Option Beta",
		"Select an authentication code option SYNTH-MENU-999:\n❯ 1. First\n  2. Second\n  3. Third",
		"Pick a method:\n❯ 1. Use password SYNTH-OPT-101\n  2. Use token SYNTH-OPT-102",
	} {
		p, ok := ParseWait(screen)
		if !ok || p.Kind != WaitKindSignIn || !p.Sensitive || p.Question != "" || len(p.Choices) != 0 {
			t.Errorf("sensitive prompt leaked or dropped %q: got %+v ok=%v", screen, p, ok)
		}
		if strings.Contains(p.Question, "SYNTH-") {
			t.Errorf("question leaked marker: %q", p.Question)
		}
		for _, c := range p.Choices {
			if strings.Contains(c.Label, "SYNTH-") {
				t.Errorf("choice leaked marker: %q", c.Label)
			}
		}
	}
}

func TestParseWaitOrdinarySensitiveProseComposerException(t *testing.T) {
	// Made-up equivalent of recorded frame 300627 and other ordinary prose
	// above the agent's own empty composer (empty input row + recognized status footer).
	for _, screen := range []string{
		"Has the computer shown any\npassword or login keychain window since restarting? If you answer no\n❯\nesc to interrupt",
		"The token was rotated SYNTH-HIDE-1.\n❯\n? for shortcuts",
		"Use the pin to keep the card visible SYNTH-HIDE-2.\n❯\n? for shortcuts",
		"The API key is stored in vault SYNTH-HIDE-3.\n›\n← for agents · ? for shortcuts",
		"Password rotation finished SYNTH-HIDE-4.\n❯ ask anything\n⏵⏵ bypass permissions on (shift+tab to cycle)",
		"Token count was 420 SYNTH-HIDE-5.\n› Ask Codex\n100% context left",
		"Did the script ask for a password SYNTH-HIDE-6?\n❯\n? for shortcuts",
		"Should I skip the token check? (y/n) SYNTH-HIDE-7\n❯\n? for shortcuts",
	} {
		p, ok := ParseWait(screen)
		if ok || !p.Sensitive || p.Question != "" || len(p.Choices) != 0 {
			t.Errorf("ordinary prose above empty composer %q: got %+v ok=%v, want ok=false Sensitive=true and no text", screen, p, ok)
		}
		if !IsComposerScreen(screen) {
			t.Errorf("expected IsComposerScreen=true for %q", screen)
		}
	}

	// Without a valid empty composer + recognized agent status footer, the broad
	// sensitive rule must still raise a text-free sign-in card.
	for _, screen := range []string{
		"Has the computer shown any\npassword or login keychain window since restarting?\n❯",
		"Password:\nLogin successful\n❯",
		"Enter your password:\n>",
		"The token was rotated.\n›",
		"Paste code here if prompted\n>\nesc to cancel",
		"Enter your password:\n❯\nEnter to confirm",
		"Enter your API key:\n>\nPress enter to continue",
		"Verify OTP:\n❯\n(Use Enter to select)",
		"Password:\n> ****\n? for shortcuts",
		"Token:\n> default-token\n? for shortcuts",
		"API key:\n❯ sk-test\n? for shortcuts",
		"Password:\n❯ x\n? for shortcuts",
		"Done.\n❯ my password\n? for shortcuts",
	} {
		p, ok := ParseWait(screen)
		if !ok || p.Kind != WaitKindSignIn || !p.Sensitive || p.Question != "" || len(p.Choices) != 0 {
			t.Errorf("without valid empty composer %q: got %+v ok=%v, want WaitKindSignIn Sensitive=true", screen, p, ok)
		}
	}

	// Completion screens and unrelated questions remain unaffected.
	for _, screen := range []string{
		"✔ Login successful. Press Enter to continue",
		"❯ /login\n⎿ Login successful\n❯\n⏵⏵ bypass permissions on (shift+tab to cycle)",
	} {
		if p, ok := ParseWait(screen); ok || p.Sensitive {
			t.Errorf("completed screen %q: got %+v ok=%v, want ok=false Sensitive=false", screen, p, ok)
		}
	}
	if p, ok := ParseWait("How should I name the output file?\n> "); !ok || p.Kind != WaitKindFree || p.Sensitive || p.Question != "How should I name the output file?" {
		t.Errorf("unrelated free question broke: %+v ok=%v", p, ok)
	}
	if !sensitiveWaitRow("A password window appeared") || permissionQuestion("Use token example?") != "A permission question is waiting" {
		t.Fatal("redaction must stay conservative")
	}
}

func TestParseWaitComposerExceptionGapsClosed(t *testing.T) {
	// Every review counterexample must raise a text-free sign-in card and
	// ComposerInputText must never report hasComposer=true under one.
	for _, screen := range []string{
		"Enter your password:\n>\nshift+tab to show",
		"Paste your key here:\n>\nctrl+o to open the browser",
		"PIN:\n>\nshift+tab to go back · esc to go back",
		"Password:\n>\nHint: ? for shortcuts",
		"Enter password:\n>\n? for help, ctrl+c to clear",
		"Enter password:\n>\n\\? for help, ctrl+c to clear",
		"Password:\n> type or paste ... here\n? for shortcuts",
		"Password:\n> try SYNTH-DEFAULT\n? for shortcuts",
		"Password:\n> ask for help\n? for shortcuts",
		"Password:\n> try \"something\" extra\n? for shortcuts",
		"Enter your password:\n>",
		"Password:\n> ****\n? for shortcuts",
		"Token:\n> default-token\n? for shortcuts",
		"API key:\n❯ sk-test\n? for shortcuts",
		"Password:\n❯ x\n? for shortcuts",
		// Unknown status line, extra prefix/suffix text, or mixed allowed/unknown segments = card (safe side).
		"The token was rotated SYNTH-UNK-1.\n❯\ncustom status line",
		"The token was rotated SYNTH-UNK-2.\n❯\n? for shortcuts · unknown status",
		"The token was rotated SYNTH-UNK-3.\n❯\n? for shortcuts · ",
		"Password:\n❯\n? for shortcuts (extra)",
		"Password:\n❯\n100% context left extra",
	} {
		p, ok := ParseWait(screen)
		if !ok || p.Kind != WaitKindSignIn || !p.Sensitive || p.Question != "" || len(p.Choices) != 0 {
			t.Errorf("review/unknown case %q: got %+v ok=%v, want WaitKindSignIn Sensitive=true and no text", screen, p, ok)
		}
		if gotText, hasComposer := ComposerInputText(screen); hasComposer || gotText != "" {
			t.Errorf("ComposerInputText(%q) = (%q, %v), want (\"\", false) under credential/unknown prompt", screen, gotText, hasComposer)
		}
	}

	// Typed text beginning with ask, type, or try is NOT empty in ComposerInputText.
	for _, tc := range []struct {
		prompt string
		want   string
	}{
		{"Worked for 12s\n> try SYNTH-DEFAULT\n? for shortcuts", "try SYNTH-DEFAULT"},
		{"Worked for 12s\n> type or paste ... here\n? for shortcuts", "type or paste ... here"},
		{"Worked for 12s\n> ask for help\n? for shortcuts", "ask for help"},
		{"Worked for 12s\n❯ try \"a\" extra\n? for shortcuts", "try \"a\" extra"},
		// Known empty/hint forms still report empty composer.
		{"Worked for 12s\n❯\n? for shortcuts", ""},
		{"Worked for 12s\n❯ ask anything\n? for shortcuts", ""},
		{"Worked for 12s\n› Ask Codex\n? for shortcuts", ""},
		{"Worked for 12s\n❯ Try \"fix lint\"\n? for shortcuts", ""},
	} {
		gotText, hasComposer := ComposerInputText(tc.prompt)
		if !hasComposer || gotText != tc.want {
			t.Errorf("ComposerInputText(%q) = (%q, %v), want (%q, true)", tc.prompt, gotText, hasComposer, tc.want)
		}
	}

	// Known status lines of Claude, Codex, agy, OpenCode, and Muse as yoke's
	// composer/dialog code already knows them (synthetic strings, not live
	// vendor captures) still give no card after a finished sign-in or above
	// ordinary sensitive prose.
	for _, screen := range []string{
		// Claude
		"❯ /login\n⎿ Login successful\n❯ Try \"fix lint\"\n⏵⏵ bypass permissions on (shift+tab to cycle)",
		"❯ /login\n⎿ Login successful\n❯ ask anything\n⏵⏵ accept edits on (shift+tab to cycle)",
		"❯ /login\n⎿ Login successful\n❯\n? for shortcuts",
		// Codex
		"› /login\n⎿ Login successful\n› Ask Codex\n← for agents · ? for shortcuts",
		"› /login\n⎿ Login successful\n›\n100% context left · ? for shortcuts",
		// agy
		"> /login\n⎿ Login successful\n>\n100% context left",
		"> /login\n⎿ Login successful\n>\n? for shortcuts",
		// OpenCode
		"> /login\n⎿ Login successful\n>\ntab to queue message",
		"> /login\n⎿ Login successful\n>\n? for shortcuts · tab to queue message",
		// Muse
		"❯ /login\n⎿ Login successful\n❯\nesc to interrupt",
		"❯ /login\n⎿ Login successful\n❯\n? for shortcuts",
	} {
		if p, ok := ParseWait(screen); ok || p.Sensitive {
			t.Errorf("finished sign-in %q: got %+v ok=%v, want ok=false Sensitive=false", screen, p, ok)
		}
	}
	for _, screen := range []string{
		"The token was rotated SYNTH-KNOWN-1.\n❯ Try \"fix lint\"\n⏵⏵ accept edits on (shift+tab to cycle)",
		"The token was rotated SYNTH-KNOWN-2.\n› Ask Codex\n100% context left · ? for shortcuts",
		"The token was rotated SYNTH-KNOWN-3.\n>\ntab to queue message",
		"The token was rotated SYNTH-KNOWN-4.\n❯\nesc to interrupt",
	} {
		if p, ok := ParseWait(screen); ok || !p.Sensitive || p.Question != "" || len(p.Choices) != 0 {
			t.Errorf("ordinary sensitive prose above known composer %q: got %+v ok=%v, want ok=false Sensitive=true", screen, p, ok)
		}
	}
}
