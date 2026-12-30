package meet

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
)

func dmProgram(t *testing.T, script string) relayDM {
	t.Helper()
	todayFixture(t)
	pinFleet(t)
	t.Setenv(chat.UnsafeLaunchEnv, "1")
	dir := t.TempDir()
	bin := filepath.Join(dir, "testagent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	cat := fleet.New(fleet.WithRoot(dir))
	if err := cat.SaveTool(fleet.Tool{Name: "testagent", Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Binary: bin, Launch: fleet.ToolLaunch{Exec: "testagent -p {prompt}"}}}); err != nil {
		t.Fatal(err)
	}
	old := invokeRelayDM
	t.Cleanup(func() { invokeRelayDM = old })
	invokeRelayDM = func(ctx context.Context, opt chat.Options, _ chat.Runner) (chat.Result, error) {
		opt.Agent, opt.Catalog, opt.Cwd, opt.ExecArgv = "testagent", cat, dir, []string{"-p", "question"}
		return chat.Invoke(ctx, opt, nil)
	}
	dm, err := ensureRelayDM("codex", "tester")
	if err != nil {
		t.Fatal(err)
	}
	return dm
}

func TestDMCompleteAnswer(t *testing.T) {
	dm := dmProgram(t, `printf '%s\n' '{"type":"assistant","session_id":"s","message":{"content":[{"type":"text","text":"first"}]}}'
i=0
while [ "$i" -lt 80 ]; do
 printf '{"type":"user","session_id":"s","log":"%05000d"}\n' 0
 i=$((i+1))
done
printf '{"type":"assistant","session_id":"s","message":{"content":[{"type":"text","text":"%090000d end"}]}}\n' 0
`)
	ev := runRelayDMTurnResult(t.Context(), dm, dm.promptAt("", "question"))
	if ev.Status != "ok" || !strings.HasPrefix(ev.Text, "first") || !strings.HasSuffix(ev.Text, strings.Repeat("0", 90000)+" end") || strings.Contains(ev.Text, "elided") {
		t.Fatalf("%s %d bytes: %.200s", ev.Status, len(ev.Text), ev.Text)
	}
}
