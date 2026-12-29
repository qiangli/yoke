package herald

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/acp"
)

const testTurns = `{"prompt":"--prompt","resume":"--resume","session":"sessionId","text":"response"}`

// fakeTurnTool answers like a tool with acp_turns: one JSON object per line,
// the session id from the first one on, and the answer last.
func fakeTurnTool(t *testing.T) (*turnRunner, string) {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	tool := filepath.Join(dir, "tool.sh")
	script := `echo "$PWD $*" >> "` + dir + `/calls"
echo '{"sessionId":"s-1","payload":{"response":"not this one"}}'
case "$*" in
*slow*) sleep 60 & echo $! > "` + dir + `/child"; wait ;;
*broken*) echo "Weekly/Monthly Limit Exhausted" >&2; exit 1 ;;
*silent*) exit 0 ;;
esac
echo 'a line that is not JSON'
echo '{"type":"result","sessionId":"s-1","response":"done"}'
`
	if err := os.WriteFile(tool, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := newTurnRunner(testTurns, []string{sh, tool, "--mode", "yolo"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r, dir
}

func say(r *turnRunner, ctx context.Context, cwd, prompt string) (acp.TurnResponse, error) {
	return r.Run(ctx, acp.TurnRequest{SessionID: "x", Cwd: cwd, Prompt: []acp.ContentBlock{acp.TextBlock(prompt)}})
}

func TestTurnRunnerGoesOnWithTheSession(t *testing.T) {
	r, dir := fakeTurnTool(t)
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"one", "--two"} {
		got, err := say(r, context.Background(), cwd, prompt)
		if err != nil || got.Text != "done" || got.StopReason != acp.StopReasonEndTurn {
			t.Fatalf("%s: %+v, %v", prompt, got, err)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "calls"))
	want := cwd + " --mode yolo --prompt=one\n" + cwd + " --mode yolo --resume s-1 --prompt=--two\n"
	if string(raw) != want {
		t.Fatalf("calls:\n%swant:\n%s", raw, want)
	}
}

func TestTurnRunnerCancelStopsTheToolAndKeepsTheSession(t *testing.T) {
	r, dir := fakeTurnTool(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for i := 0; i < 200; i++ {
			if b, _ := os.ReadFile(filepath.Join(dir, "child")); len(b) > 0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		cancel()
	}()
	began := time.Now()
	got, _ := say(r, ctx, dir, "slow")
	if got.StopReason != acp.StopReasonCancelled {
		t.Fatalf("stop reason %q", got.StopReason)
	}
	if took := time.Since(began); took > 20*time.Second {
		t.Fatalf("the cancel waited %s for the running command", took)
	}
	if _, err := say(r, context.Background(), dir, "again"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "calls")); !strings.Contains(string(raw), "--resume s-1 --prompt=again") {
		t.Fatalf("the first turn's session was lost:\n%s", raw)
	}
}

func TestTurnRunnerReportsAFailedTurn(t *testing.T) {
	r, dir := fakeTurnTool(t)
	if _, err := say(r, context.Background(), dir, "broken"); err == nil || !strings.Contains(err.Error(), "Limit Exhausted") {
		t.Fatalf("err = %v, want the tool's own words", err)
	}
	if got, err := say(r, context.Background(), dir, "silent"); err == nil {
		t.Fatalf("no answer was reported as %+v", got)
	}
}
