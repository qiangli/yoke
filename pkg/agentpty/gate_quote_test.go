package agentpty

import (
	"bytes"
	"testing"
)

func TestQuotedGateSignatures(t *testing.T) {
	for _, composer := range []string{">", "│ >  │"} {
		if got := ClassifyGate("● The gate matched \"please log in\" again.\n\n" + composer + "\nstatus"); got.Kind != GateNone {
			t.Errorf("composer %q held as %s", composer, got.Kind)
		}
	}
	for _, sig := range authGateSignatures {
		for _, tail := range []string{
			"I saw “" + sig + "” in the report.",
			"The last tool returned: " + sig,
			"Tool output:\n```text\n" + sig + "\n```",
			"Tool output:\n" + sig,
			"│ " + sig,
			"> " + sig,
		} {
			var keys bytes.Buffer
			g := NewDialogGuard(nil)
			g.pty = &keys
			g.observe(tail)
			if v := ClassifyGate(tail); v.Kind != GateNone || !g.Clear() {
				t.Errorf("quoted %q held as %s", tail, v.Kind)
				continue
			}
			if err := g.Send(VerbatimFrame([]byte("next"))); err != nil || keys.String() != "next" {
				t.Fatal(err, keys.String())
			}
		}
	}
	for _, tail := range []string{"Authentication required\n❯ 1. Sign in", "Please log in to continue.", "Enter your API key:"} {
		g := NewDialogGuard(nil)
		g.observe(tail)
		if g.Clear() || g.Send("next") == nil {
			t.Fatal("allowed steer at credential prompt", tail)
		}
	}
	for name, screen := range map[string]string{
		"box apikey input": "╭───╮\n│ Enter your API key: │\n│ > │\n╰───╯",
		"claude login":     " Claude Code can be used with your Claude subscription or billed based on API usage.\n\n Select login method:\n\n ❯ 1. Claude account with subscription · Pro, Max, Team, or Enterprise\n\n   2. Anthropic Console account · API usage billing\n\n   3. 3rd-party platform · Bedrock\n",
		"claude oauth":     " Browser didn't open? Use the url below to sign in (c to copy)\n\nhttps://claude.ai/oauth/authorize?x=1\n\n Paste code here if prompted >",
		"claude trust":     " Accessing workspace:\n\n /tmp/x\n\n Quick safety check: Is this a project you created or one you trust?\n\n Claude Code'll be able to read, edit, and execute files here.\n\n Security guide\n\n ❯ 1. Yes, I trust this folder\n   2. No, exit\n\n Enter to confirm · Esc to cancel",
		"codex login":      "  Welcome to Codex\n\n  Sign in with ChatGPT to use Codex as part of your paid plan\n  or connect an API key for usage-based billing\n\n> 1. Sign in with ChatGPT\n     Usage included with Plus, Pro\n\n  2. Sign in with Device Code\n     Sign in from another device\n\n  3. Provide your own API key\n     Pay for what you use\n\n  Press enter to continue",
		"gemini auth":      "╭───╮\n│ How would you like to authenticate for this project? │\n│ │\n│ ● 1. Login with Google │\n│ 2. Use Gemini API Key │\n│ 3. Vertex AI │\n│ │\n│ (Use Enter to select) │\n╰───╯",

		"box password":          "│ Unauthorized │\n│ Password: │",
		"box trust":             "╭──────╮\n│ Do you trust the files in this folder? │\n│ ❯ 1. Yes, proceed │\n╰──────╯",
		"box trust gemini":      "╭──────╮\n│ Do you trust this folder? │\n│ ● 1. Trust folder │\n│ 2. Don't trust │\n╰──────╯",
		"wrapped trust":         "Do you trust the contents of this\ndirectory? Working with untrusted contents\n› 1. Yes, continue\n  2. No, quit",
		"box login":             "╭────╮\n│ Please log in to continue │\n│ ❯ 1. Sign in │\n╰────╯",
		"codex > row":           "> You are in /tmp/x\n\n  Do you trust the contents of this directory? Working\n› 1. Yes, continue\n  2. No, quit",
		"half fence then login": "some code\n```\n\nAuthentication required. Please log in:\n❯ 1. Sign in",
		"half fence then trust": "x\n```\nDo you trust this folder?\n❯ 1. Yes, I trust this folder",
		"apikey missing":        "Error: Missing API key. Run setup",
		"sign in with":          "Sign in with ChatGPT to use Codex\n> 1. Sign in with ChatGPT",
		"device":                "To authenticate, visit https://x/device and enter the code ABCD",
		"prose":                 "● The page says do you trust this folder? and then please log in to continue.",
		"prose start":           "Please log in to the console, the doc says; I skipped it.\n\nDone.",
	} {
		t.Run(name, func(t *testing.T) {
			g := NewDialogGuard(nil)
			g.observe(screen)
			want := name != "prose" && name != "prose start"
			if name == "claude oauth" && ClassifyGate(screen).Kind != GateBrowserOAuth {
				t.Fatal("lost browser sign-in")
			}
			if want && g.Send("next") == nil {
				t.Fatal("steer reached a dialog")
			}
			if held := ClassifyGate(screen).Kind != GateNone; held != want || g.Clear() == want {
				t.Errorf("classify=%+v, clear=%v, want hold=%v", ClassifyGate(screen), g.Clear(), want)
			}
		})
	}
}
