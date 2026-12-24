package agentpty

import (
	"bytes"
	"testing"
)

func TestQuotedGateSignatures(t *testing.T) {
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
			if want && g.Send("next") == nil {
				t.Fatal("steer reached a dialog")
			}
			if held := ClassifyGate(screen).Kind != GateNone; held != want || g.Clear() == want {
				t.Errorf("classify=%+v, clear=%v, want hold=%v", ClassifyGate(screen), g.Clear(), want)
			}
		})
	}
}
