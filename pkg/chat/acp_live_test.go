package chat

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/acp"
	"github.com/qiangli/yoke/pkg/agentlaunch"
)

// TestLiveACPProof asks real agents over ACP. It spends their quota, so it runs
// only for the agents named in BASHY_LIVE_ACP (comma separated), with the home in
// BASHY_LIVE_HOME. A tool gets
// acp_default in the catalog only after its agents pass here.
func TestLiveACPProof(t *testing.T) {
	names := os.Getenv("BASHY_LIVE_ACP")
	if names == "" {
		t.Skip("set BASHY_LIVE_ACP=AGENT,... to ask real agents")
	}
	// The package runs its tests in an empty home; a login and the installed
	// tools are in the real one.
	if home := os.Getenv("BASHY_LIVE_HOME"); home != "" {
		t.Setenv("HOME", home)
	}
	t.Setenv(agentlaunch.ACPEnv, "1")
	for _, name := range strings.Split(names, ",") {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			began := time.Now()
			s, err := Start(ctx, name, SessionOptions{Cwd: t.TempDir(), Prompt: "The code word is PLUM. Reply with exactly: READY"})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if got := s.Rung(); got != agentlaunch.RungACPNative || s.acp == nil {
				t.Fatalf("driven on %s, not over ACP", got)
			}
			t.Logf("opened after %s", time.Since(began).Round(time.Millisecond))
			turn := func(want string) {
				t.Helper()
				from := time.Now()
				defer func() { t.Logf("%s after %s", want, time.Since(from).Round(time.Millisecond)) }()
				if err := s.WaitIdle(ctx, time.Second); err != nil {
					t.Fatal(err)
				}
				if got := s.Turn(); !strings.Contains(got, want) || s.ACPStopReason() != string(acp.StopReasonEndTurn) {
					t.Fatalf("answer %q, stop %q; want %q", got, s.ACPStopReason(), want)
				}
			}
			turn("READY")
			if err := s.Say("What is the code word? Reply with that one word only."); err != nil {
				t.Fatal(err)
			}
			turn("PLUM")
			t.Logf("%s model %s: two turns over ACP", name, s.launch.Model)
		})
	}
}
