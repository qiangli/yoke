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
}
