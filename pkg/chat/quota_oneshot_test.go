package chat

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/llmbudget"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/throttle"
)

func isolateQuotaTest(t *testing.T) {
	t.Helper()
	setTestHome(t, t.TempDir())
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	t.Setenv("BASHY_COORD_DIR", t.TempDir())
	restore := llmbudget.SetDefault(llmbudget.New(llmbudget.Config{StatePath: t.TempDir() + "/meter.json"}))
	t.Cleanup(restore)
	old := quotaLauncher
	quotaLauncher = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Session: "manager", Start: "start"}, nil }
	t.Cleanup(func() { quotaLauncher = old })
}

type quotaAnswer struct {
	output string
	code   int
	calls  int
	onRun  func() error
}

func (r *quotaAnswer) Run(context.Context, string, []string, string) (string, int, error) {
	r.calls++
	if r.onRun != nil {
		if err := r.onRun(); err != nil {
			return "", 1, err
		}
	}
	return r.output, r.code, nil
}

// The chat front door is the judge: it must refuse before running a vendor,
// preserve the reset instant, and leave one actionable board notice.
func TestChatOneShotQuotaContract(t *testing.T) {
	permitUnsafeLaunch(t)
	fleettest.Ring(t)
	root := t.TempDir()
	cat := fleet.New(fleet.WithRoot(root))
	for _, a := range []fleet.Agent{{Name: "spent", Tool: "codex", Model: "gpt-5.5"}, {Name: "free", Tool: "claude", Model: "opus5"}} {
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}
	oldCat := newCatalog
	newCatalog = func() *fleet.Catalog { return fleet.New(fleet.WithRoot(root)) }
	t.Cleanup(func() { newCatalog = oldCat })
	isolateQuotaTest(t)
	now := time.Date(2027, 1, 1, 7, 0, 0, 0, time.Local)
	oldNow := quotaNow
	quotaNow = func() time.Time { return now }
	t.Cleanup(func() { quotaNow = oldNow })
	r := &quotaAnswer{output: "429 Subscription quota exhausted. Your usage window resets at 2027-01-04T00:00:00Z", code: 1}
	r.onRun = func() error {
		_, err := coord.AcquireRef(context.Background(), coord.Request{Ref: coord.ParseRef("name:quota-task"),
			Holder: principal.Ref{Kind: principal.KindAgent, Name: "spent", Episode: "one-shot", Host: "test"}, Story: "42", Intent: "test"})
		return err
	}
	opt := Options{Agent: "spent", Instruction: "finish todo 42", Task: "todo 42", Cwd: t.TempDir(), ReadOnly: true}
	res, err := Invoke(context.Background(), opt, r)
	if err == nil || res.ExitCode == 0 {
		t.Fatalf("quota answer: %+v %v", res, err)
	}
	if r.calls != 1 {
		t.Fatalf("calls = %d", r.calls)
	}
	until, paused := throttle.Status(room.Dir(), "spent", now)
	wantUntil := time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)
	if !paused || !until.Until.Equal(wantUntil) {
		t.Fatalf("pause = %+v, active=%t; want %v", until, paused, wantUntil)
	}
	blocked := &quotaAnswer{output: "done", code: 0}
	res, err = Invoke(context.Background(), opt, blocked)
	if err == nil || res.ExitCode == 0 || blocked.calls != 0 {
		t.Fatalf("refusal: %+v %v, calls=%d", res, err, blocked.calls)
	}
	for _, s := range []string{"spent", "2027", "--agent", "--allow-premium"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("refusal missing %q: %v", s, err)
		}
	}
	if !strings.Contains(err.Error(), "next: bashy chat --agent ") {
		t.Fatalf("no alternative command: %v", err)
	}
	_, suggestion, _ := strings.Cut(err.Error(), "next: bashy chat --agent ")
	suggested := strings.TrimSuffix(strings.Fields(suggestion)[0], ";")
	_, _, alternativeModel, bindErr := cat.Binding(suggested)
	_, _, spentModel, spentErr := cat.Binding("spent")
	if bindErr != nil || spentErr != nil || suggested == "spent" || alternativeModel.Band < spentModel.Band {
		t.Fatalf("alternative %q has wrong level: %v %v", suggested, bindErr, spentErr)
	}
	oldRunner := chatRunnerOverride
	chatRunnerOverride = blocked
	t.Cleanup(func() { chatRunnerOverride = oldRunner })
	front := NewChatCmd()
	var cliOutput bytes.Buffer
	front.SetOut(&cliOutput)
	front.SetErr(&cliOutput)
	front.SetArgs([]string{"--agent", "spent", "--instruction", "retry todo 42", "--cwd", t.TempDir(), "--json"})
	if err := front.Execute(); err == nil || !strings.Contains(err.Error(), "next: bashy chat --agent ") || blocked.calls != 0 {
		t.Fatalf("chat CLI refusal: %v, calls=%d", err, blocked.calls)
	}
	if _, err := Invoke(context.Background(), Options{Agent: "free", Instruction: "ok", Cwd: t.TempDir(), ReadOnly: true}, blocked); err != nil {
		t.Fatalf("alternative: %v", err)
	}
	if _, err := Invoke(context.Background(), Options{Agent: "spent", Instruction: "try anyway", Cwd: t.TempDir(), ReadOnly: true, AllowPremium: true}, blocked); err != nil {
		t.Fatalf("override: %v", err)
	}
	now = now.Add(4 * 24 * time.Hour)
	if _, err := Invoke(context.Background(), opt, blocked); err != nil {
		t.Fatalf("after reset: %v", err)
	}
	claims, err := coord.List(coord.DefaultDir())
	if err != nil || len(claims) != 0 {
		t.Fatalf("claims: %+v %v", claims, err)
	}
	posts, err := bus.Posts()
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 1 || posts[0].To != "manager" || !strings.Contains(posts[0].Body, "todo 42") ||
		!strings.Contains(posts[0].Body, "spent") || !strings.Contains(posts[0].Body, "2027") {
		t.Fatalf("notices: %+v", posts)
	}
}

func TestChatOneShotQuotedQuotaAndSuccessDoNotPause(t *testing.T) {
	permitUnsafeLaunch(t)
	pinCatalog(t)
	oldNow := quotaNow
	quotaNow = func() time.Time { return time.Date(2027, 1, 1, 7, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { quotaNow = oldNow })
	for _, tc := range []struct {
		output string
		code   int
	}{
		{"Tests failed. The fake server returned 429 Subscription quota exhausted. Your usage window resets at 2027-01-04T00:00:00Z", 1},
		{"I could not finish: the docs say a rate limit applies, retry after 3600 seconds.", 1},
		{"Error: build failed\nnote: quota handling is covered in 5 minutes by the next job", 1},
		{"```\n429 Subscription quota exhausted. Your usage window resets at 2027-01-04T00:00:00Z\n```", 1},
		{"Example output: 429 quota exhausted, resets at 2027-01-04T00:00:00Z", 1},
		{`The user quoted "429 Subscription quota exhausted. Your usage window resets at 2027-01-04T00:00:00Z"`, 1},
		{"429 Subscription quota exhausted. Your usage window resets at 2027-01-04T00:00:00Z", 0},
	} {
		t.Run(tc.output, func(t *testing.T) {
			isolateQuotaTest(t)
			r := &quotaAnswer{output: tc.output, code: tc.code}
			if _, err := Invoke(context.Background(), Options{Agent: "codex", Instruction: "explain quote", Cwd: t.TempDir(), ReadOnly: true}, r); err != nil {
				t.Fatal(err)
			}
			if _, paused := throttle.TerminalQuota(tc.output, tc.code, quotaNow()); paused {
				t.Error("unexpected pause")
			}
			posts, err := bus.Posts()
			if err != nil || len(posts) != 0 {
				t.Fatalf("notices: %+v %v", posts, err)
			}
		})
	}
}
