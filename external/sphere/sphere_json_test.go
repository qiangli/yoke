package sphere

import "testing"

// The bashy front door passes --json through only when the command owns it.
func TestSphereDeclaresJSONForPassthrough(t *testing.T) {
	cmd := NewSphereCmd()
	if cmd.Flags().Lookup("json") == nil {
		t.Fatal("peer must declare --json so `bashy peer chat read --json` reaches the chat subcommand")
	}
}
