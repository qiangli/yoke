package chat

import "testing"

func TestAutopilotAgentPermission(t *testing.T) {
	for _, tc := range []struct{ level, want string }{{"observe", "deny"}, {"approve", "ask"}, {"auto", "auto"}, {"invalid", "deny"}} {
		t.Run(tc.level, func(t *testing.T) {
			t.Setenv("BASHY_AUTOPILOT_LEVEL", tc.level)
			if got := agentPermission("fixture", nil); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}
