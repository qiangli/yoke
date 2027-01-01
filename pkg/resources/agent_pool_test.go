//go:build !windows

package resources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/weave"
)

func TestPoolFakeChat(t *testing.T) {
	id := os.Getenv("POOL_TEST_CLONE")
	if id == "" {
		return
	}
	cmd := chat.NewChatCmd()
	cmd.SetArgs(append([]string{"-i", "--agent", id}, flag.Args()...))
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

func fakePoolBackend(t *testing.T) poolBackend {
	home, err := os.MkdirTemp("/tmp", "pool-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	for _, k := range []string{"BASHY_AGENT", "BASHY_INSTANCE", "BASHY_INSTANCE_UUID", "BASHY_AGENT_ID", "BASHY_AGENTS_PATH", "BASHY_TOOLS_PATH", "BASHY_MODELS_PATH", "BASHY_ROOM_DIR", "BASHY_MB_DIR", "BASHY_MAILBOX_DIR", "BASHY_SPRINT_LEASE_TOKEN"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FLEET_DIR", filepath.Join(home, "fleet"))
	t.Setenv("PATH", home+":/bin:/usr/bin")
	if err := os.WriteFile(filepath.Join(home, "poolfake"), []byte("#!/bin/sh\nif [ $# -gt 1 ]; then echo PROBE_OK; exit; fi\necho '>'\nwhile read line; do echo \"$line\"; done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := fleet.New()
	if err := c.SaveTool(fleet.Tool{Name: "poolfake", Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Launch: fleet.ToolLaunch{Exec: "poolfake {model} {prompt}", SteerExec: "poolfake {model}"}}}); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveModel(fleet.Model{Name: "fakemodel", Kind: fleet.ModelKindLocal, Provider: "fake", Band: 4}); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveAgent(fleet.Agent{Name: "fixture", Tool: "poolfake", Model: "fakemodel"}); err != nil {
		t.Fatal(err)
	}
	b := poolBackend{command: func(id string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestPoolFakeChat$", "--")
		cmd.Env = append(os.Environ(), "POOL_TEST_CLONE="+id)
		cmd.Stderr = os.Stderr
		cmd.Stdout = os.Stderr
		return cmd
	}}
	return b
}

func fixturePool(b poolBackend) *agentpool.Pool {
	return &agentpool.Pool{
		Dir: os.Getenv("HOME"), Backend: b,
		Agents: []dispatch.Agent{{Name: "fixture", Tool: "poolfake", Model: "fakemodel", Band: 4}},
		Host:   agentpool.Host{Measured: true, CPU: 4, MemoryBytes: 4 << 30, DiskBytes: 4 << 30},
	}
}

func installPoolGate(t *testing.T) {
	t.Helper()
	const script = `#!/bin/sh
if [ "$#" -gt 1 ]; then echo PROBE_OK; exit; fi
[ "$#" = 1 ] && [ "$1" = fakemodel ] || exit 3
echo $$ > tool.pid
if [ ! -f accepted ]; then
 echo Starting
 sleep 0.3
 echo "Trust this folder?"
 echo "❯ 1. Yes, I trust this folder"
 echo "  2. No, exit"
 read -r answer || exit 1
 [ -z "$answer" ] || exit 2
 touch accepted
 [ ! -f line_mode ] && printf '\033[2J'
fi
echo '>'
while read -r line; do echo "$line" >> received; done
`
	if err := os.WriteFile("poolfake", []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestPoolTrustReconcile(t *testing.T) {
	for _, tc := range []struct {
		name, setting, flag string
		allow               bool
	}{
		{"default", "", "", false},
		{"override", `"yolo":true,`, "--yolo=false", false},
		{"flag", `"yolo":false,`, "--yolo", true},
		{"setting", `"yolo":true,`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fakePoolBackend(t)
			home := os.Getenv("HOME")
			t.Chdir(home)
			installPoolGate(t)
			if tc.name == "setting" {
				if err := os.WriteFile("line_mode", nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			cfg := "{" + tc.setting + `"bindings":["fixture"],"vendors":{"poolfake":{"min":1}}}`
			if err := os.WriteFile("settings.json", []byte(cfg), 0600); err != nil {
				t.Fatal(err)
			}
			p := fixturePool(b)
			cmd := agentpool.NewCommand(func(context.Context) (*agentpool.Pool, error) { return p, nil })
			args := []string{"reconcile"}
			if tc.flag != "" {
				args = append(args, tc.flag)
			}
			cmd.SetArgs(args)
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			err := cmd.ExecuteContext(ctx)
			seats, loadErr := p.Sessions()
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			for _, s := range seats {
				defer b.Stop(context.Background(), s)
			}
			if !tc.allow {
				if err == nil || !strings.Contains(err.Error(), "bashy fleet pool reconcile --yolo") || len(seats) != 0 {
					t.Fatalf("seats=%v err=%v", seats, err)
				}
				data, _ := os.ReadFile("tool.pid")
				pid, e := strconv.Atoi(strings.TrimSpace(string(data)))
				if e != nil {
					t.Fatal(e)
				}
				for deadline := time.Now().Add(2 * time.Second); room.PidAlive(pid); time.Sleep(20 * time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal("tool survived failed start")
					}
				}
				return
			}
			if err != nil || len(seats) != 1 || !seats[0].Yolo {
				t.Fatalf("seats=%v err=%v", seats, err)
			}
			card, ok, err := room.Find(seats[0].ID)
			if !ok || err != nil {
				t.Fatalf("session missing: %v", err)
			}
			if err := agentpty.BrokerSay(card.CtlSock, "brief after trust"); err != nil {
				t.Fatal(err)
			}
			for {
				data, _ := os.ReadFile("received")
				if strings.Contains(string(data), "brief after trust") {
					break
				}
				if ctx.Err() != nil {
					t.Fatalf("brief missing: %q", data)
				}
				time.Sleep(50 * time.Millisecond)
			}
			if data, _ := os.ReadFile("settings.json"); string(data) != cfg {
				t.Fatal("override changed settings")
			}
		})
	}
}

func TestPoolCatalogYolo(t *testing.T) {
	b := fakePoolBackend(t)
	t.Chdir(os.Getenv("HOME"))
	t.Setenv("CLAUDE_CONFIG_DIR", os.Getenv("HOME"))
	cat := fleet.New()
	tool, _ := cat.Tool("poolfake")
	tool.CLI.Launch.Unsafe.Canonical = "--fixture-approve"
	tool.CLI.Launch.SteerExec = "poolfake {model} --fixture-approve"
	tool.CLI.Launch.TrustPreseed = ".claude.json"
	if err := cat.SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("poolfake", []byte(`#!/bin/sh
[ "$#" = 2 ] && [ "$2" = --fixture-approve ] || exit 3
grep -q hasTrustDialogAccepted .claude.json || exit 4
echo '>'
while read -r line; do echo "$line"; done
`), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("settings.json", []byte(`{"bindings":["fixture"],"yolo":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	p := fixturePool(b)
	s, err := p.Lease(t.Context(), agentpool.Request{Role: "manager", Band: 4, Repo: p.Dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(t.Context(), s); err != nil {
		t.Fatal(err)
	}
}

func TestPoolBackgroundPTY(t *testing.T) {
	b := fakePoolBackend(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, err := b.Start(ctx, dispatch.Agent{Name: "fixture", Tool: "poolfake", Model: "fakemodel", Band: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := b.Stop(context.Background(), s); err != nil {
			t.Error(err)
		}
	}()
	card, ok, err := room.Find(s.ID)
	if !ok || err != nil || card.LogPath == "" || !chat.SteerableCard(card) {
		t.Fatalf("missing attachable session: %+v %v", card, err)
	}
	if err := b.Probe(ctx, s); err != nil {
		t.Fatal(err)
	}
}

// The installed bashy runs chat as a child of the process the pool launches.
// The session is then held by the child: Start must adopt it, and Stop must
// end it.
func TestPoolBackgroundLauncherChild(t *testing.T) {
	b := fakePoolBackend(t)
	inner := b.command
	b.command = func(id string) *exec.Cmd {
		c := inner(id)
		cmd := exec.Command("/bin/sh", "-c", `"$@"; exit $?`, "sh")
		cmd.Args = append(cmd.Args, c.Args...)
		cmd.Env, cmd.Stderr, cmd.Stdout = c.Env, c.Stderr, c.Stdout
		return cmd
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, err := b.Start(ctx, dispatch.Agent{Name: "fixture", Tool: "poolfake", Model: "fakemodel", Band: 4})
	if err != nil {
		t.Fatal(err)
	}
	card, ok, err := room.Find(s.ID)
	if !ok || err != nil || card.PID != s.PID {
		t.Fatalf("session does not name its holder: %+v %+v %v", s, card, err)
	}
	if err := b.Probe(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(context.Background(), s); err != nil || room.PidAlive(s.PID) {
		t.Fatalf("holder survived stop: %v", err)
	}
}

func TestSprintBandHandoffPTY(t *testing.T) {
	t.Run("end", func(t *testing.T) { exerciseBandHandoff(t, false) })
	t.Run("handback", func(t *testing.T) { exerciseBandHandoff(t, true) })
}
func exerciseBandHandoff(t *testing.T, handback bool) {
	b := fakePoolBackend(t)
	// The reviewer is another member: a sprint's manager never checks its own work.
	if err := fleet.New().SaveAgent(fleet.Agent{Name: "planner", Tool: "poolfake", Model: "fakemodel"}); err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("HOME")
	t.Chdir(home)
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_COORD_DIR", filepath.Join(home, "coord"))
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_AGENTIC", "")
	t.Setenv("WEAVE_CONDUCTOR", "planner")
	if err := room.Join(room.Card{ID: "planner", Nick: "planner", PID: os.Getpid(), Mode: "interactive", Caps: []string{"steer-inbox:review-inbox"}}); err != nil {
		t.Fatal(err)
	}
	defer room.Leave("planner")
	p := fixturePool(b)
	// Handback exercises replacing an attended warm seat via --yolo.
	cfg := `{"bindings":["fixture"],"yolo":` + strconv.FormatBool(!handback) + `,"vendors":{"poolfake":{"min":1,"max":2}}}`
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := p.Reconcile(t.Context())
	if err != nil || len(first.Sessions) != 1 {
		t.Fatal(first, err)
	}
	defer func() {
		cards, _ := room.Members()
		for _, c := range cards {
			if strings.HasPrefix(c.ID, "pool-") {
				if ident, err := LookupProcessIdentity(context.Background(), c.PID); err == nil {
					_ = b.Stop(context.Background(), agentpool.Session{PID: c.PID, StartID: ident.StartID, ID: c.ID, Agent: p.Agents[0]})
				}
			}
		}
	}()
	run := func(args ...string) string {
		t.Helper()
		cmd := weave.NewSprintCmd(weave.WithSprintPool(func(context.Context) (*agentpool.Pool, error) { return p, nil }))
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out.String())
		}
		return out.String()
	}
	run("add", "sandbox", "--primary-goal", "exercise pool", "--spec", "fixture.md")
	run("start", "1", "--owner", "planner", "--for", "1h")
	original := first.Sessions[0]
	// The pool's only member cannot manage the sprint it would also check.
	var refusal bytes.Buffer
	same := weave.NewSprintCmd(weave.WithSprintPool(func(context.Context) (*agentpool.Pool, error) { return p, nil }))
	same.SetOut(&refusal)
	same.SetErr(&refusal)
	same.SetArgs([]string{"handoff", "1", "--to", "band:L4", "--reviewer", "fixture", "-m", "verify sandbox"})
	if err := same.Execute(); err == nil || !strings.Contains(refusal.String(), "no independent manager") {
		t.Fatalf("same member as manager and reviewer: %v %s", err, refusal.String())
	}
	if seats, err := p.Sessions(); err != nil || len(seats) != 1 || seats[0].ID != original.ID || seats[0].Lease != "" {
		t.Fatalf("a refused handoff changed the pool: %v %v", seats, err)
	}
	args := []string{"handoff", "1", "--to", "band:L4", "--reviewer", "planner", "-m", "verify sandbox"}
	if handback {
		installPoolGate(t)
		args = append(args, "--yolo")
	}
	out := run(args...)
	if handback {
		seats, err := p.Sessions()
		if err != nil || len(seats) != 1 || seats[0].ID == original.ID || !seats[0].Yolo {
			t.Fatalf("wrong launch policy: %v %v", seats, err)
		}
		original = seats[0]
	}
	if !strings.Contains(out, original.ID) || strings.Contains(out, "sent by mb") {
		t.Fatal(out)
	}
	card, _, _ := room.Find(original.ID)
	// The steer relay can retain the trust text until its 25s readiness timeout.
	deadline := time.Now().Add(40 * time.Second)
	for {
		data, _ := os.ReadFile(card.LogPath)
		if handback {
			data, _ = os.ReadFile("received")
		}
		if bytes.Contains(data, []byte("verify sandbox")) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("brief never reached fake PTY: %s", data)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if handback {
		t.Setenv("WEAVE_CONDUCTOR", original.ID)
		run("take", "1", "--owner", original.ID)
		run("handoff", "1", "--to", "planner", "-m", "ready for review")
		// b6d6b8dc keeps the pool seat alive on handback so the return address
		// remains reachable until the sprint actually ends.
		var kept agentpool.Status
		data, err := os.ReadFile(filepath.Join(home, "state.json"))
		if err != nil || json.Unmarshal(data, &kept) != nil || len(kept.Sessions) != 1 || kept.Sessions[0].ID != original.ID || kept.Sessions[0].Lease == "" || !room.PidAlive(original.PID) {
			t.Fatalf("expected pool seat kept alive on handback: %s %v", data, err)
		}
		if shown := run("show", "1"); !strings.Contains(shown, "handoff to planner") {
			t.Fatalf("expected sprint handed back to planner, got: %s", shown)
		}
		t.Setenv("WEAVE_CONDUCTOR", "planner")
	}
	run("take", "1", "--owner", "planner")
	run("end", "1", "--no-scorecard")
	var state agentpool.Status
	data, err := os.ReadFile(filepath.Join(home, "state.json"))
	if err != nil || json.Unmarshal(data, &state) != nil || len(state.Sessions) != 1 || state.Sessions[0].ID == original.ID || state.Sessions[0].Lease != "" || room.PidAlive(original.PID) {
		t.Fatalf("not recycled: %s %v", data, err)
	}
	if err := b.Stop(t.Context(), state.Sessions[0]); err != nil {
		t.Error(err)
	}
}

func TestOpenAgentPoolResolvesVaultKeyWithoutMutatingEnv(t *testing.T) {
	fakePoolBackend(t)
	cfgDir := os.Getenv("XDG_CONFIG_HOME")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("BASHY_SECRETS_TOKEN", "fixture-token")
	for _, k := range []string{"ZAI_API_KEY", "ZAI_TOKEN", "ZAI_KEY", "ZAI"} {
		os.Unsetenv(k)
		t.Cleanup(func() { os.Unsetenv(k) })
	}

	const secretVal = "secret-zai-fixture-do-not-leak"
	vaultHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		vaultHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"secrets":[{"name":"host-zai","value":"` + secretVal + `"}]}`))
	}))
	defer srv.Close()
	t.Setenv("BASHY_CLOUDBOX_URL", srv.URL)

	if err := os.MkdirAll(filepath.Join(cfgDir, "bashy"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "bashy", "secrets.map"), []byte("ZAI_API_KEY=@host-zai\n"), 0600); err != nil {
		t.Fatal(err)
	}

	cat := fleet.New()
	if err := cat.SaveModel(fleet.Model{Name: "vaultmodel", Kind: fleet.ModelKindAPI, APIKeyRef: "zai", Provider: "openai-compat", Band: 4}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveModel(fleet.Model{Name: "vaultmodel2", Kind: fleet.ModelKindAPI, APIKeyRef: "zai", Provider: "openai-compat", Band: 3}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveModel(fleet.Model{Name: "unboundmodel", Kind: fleet.ModelKindAPI, APIKeyRef: "missingref", Provider: "openai-compat", Band: 4}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []fleet.Agent{
		{Name: "vault-agent", Tool: "poolfake", Model: "vaultmodel"},
		{Name: "vault-agent-2", Tool: "poolfake", Model: "vaultmodel2"},
		{Name: "unbound-agent", Tool: "poolfake", Model: "unboundmodel"},
	} {
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}

	origOut, origErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = wOut, wErr
	defer func() { os.Stdout, os.Stderr = origOut, origErr }()

	p, openErr := OpenAgentPool(t.Context())
	var cmdBuf bytes.Buffer
	cmd := agentpool.NewCommand(OpenAgentPool)
	cmd.SetOut(&cmdBuf)
	cmd.SetErr(&cmdBuf)
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetArgs([]string{"bind", "vault-agent"})
	bindErr := cmd.ExecuteContext(t.Context())

	_ = wOut.Close()
	_ = wErr.Close()
	os.Stdout, os.Stderr = origOut, origErr
	outBytes, _ := io.ReadAll(rOut)
	errBytes, _ := io.ReadAll(rErr)
	_ = rOut.Close()
	_ = rErr.Close()

	for _, captured := range []string{string(outBytes), string(errBytes), cmdBuf.String()} {
		if strings.Contains(captured, secretVal) {
			t.Fatalf("leaked secret value in output: %q", captured)
		}
	}
	for _, k := range []string{"ZAI_API_KEY", "ZAI_TOKEN", "ZAI_KEY", "ZAI"} {
		if got, set := os.LookupEnv(k); set || got != "" {
			t.Fatalf("caller env %s was mutated: set=%v val=%q", k, set, got)
		}
	}
	if openErr != nil {
		t.Fatalf("OpenAgentPool: %v", openErr)
	}
	if !slices.ContainsFunc(p.Agents, func(a dispatch.Agent) bool { return a.Name == "vault-agent" }) {
		t.Fatalf("vault-agent missing from pool agents: %+v", p.Agents)
	}
	if slices.ContainsFunc(p.Agents, func(a dispatch.Agent) bool { return a.Name == "unbound-agent" }) {
		t.Fatalf("unbound-agent unexpectedly active in pool agents: %+v", p.Agents)
	}
	if bindErr != nil {
		t.Fatalf("fleet pool bind vault-agent failed: %v", bindErr)
	}
}

// Mail to a leased member is typed into its live session, and stays in the
// member's inbox when that session has ended.
func TestMemberMailReachesLeasedSession(t *testing.T) {
	b := fakePoolBackend(t)
	home := os.Getenv("HOME")
	t.Chdir(home)
	p := fixturePool(b)
	p.Dir = filepath.Join(home, "fleet", "pool")
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.Dir, "settings.json"), []byte(`{"bindings":["fixture"],"yolo":true,"vendors":{"poolfake":{"max":1}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := p.Lease(t.Context(), agentpool.Request{Member: "fixture", Role: "worker", Repo: home})
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			_ = p.Release(context.Background(), s.Lease)
		}
	}()
	rec, err := bus.ResolveRecipient("fixture")
	if err != nil || rec.Addr != "fixture" {
		t.Fatalf("mail to the member goes to %+v %v", rec, err)
	}
	if err := bus.Publish(bus.Notification{To: rec.Addr, Principal: "tester", Body: "hello-member"}); err != nil {
		t.Fatal(err)
	}
	card, ok, err := room.Find(s.ID)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		screen, _ := os.ReadFile(card.LogPath)
		// The read mark follows the typing, so wait for both.
		unread, err := bus.UnreadPending("fixture")
		if bytes.Contains(screen, []byte("hello-member")) && err == nil && len(unread) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the session never got the mail: %q", screen)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := p.Release(context.Background(), s.Lease); err != nil {
		t.Fatal(err)
	}
	released = true
	mail, err := bus.ReadPending("fixture")
	if err != nil || len(mail) != 1 || mail[0].Body != "hello-member" || mail[0].Unread() {
		t.Fatalf("member inbox after release: %+v %v", mail, err)
	}
}

func TestTodayProjectDirectory(t *testing.T) {
	b := fakePoolBackend(t)
	p := fixturePool(b)
	dir := t.TempDir()
	if _, err := p.Bind(t.Context(), "fixture"); err != nil {
		t.Fatal(err)
	}
	var launched *exec.Cmd
	makeCommand := b.command
	b.command = func(id string) *exec.Cmd { launched = makeCommand(id); return launched }
	p.Backend = b
	session, err := p.LeaseForOwner(t.Context(), agentpool.Request{Member: "fixture", Repo: dir, Role: "worker", Task: "prepare the plan"}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Release(context.Background(), session.Lease)
	if launched == nil || launched.Dir != dir || !slices.Contains(launched.Args, "--no-yolo") {
		t.Fatal("wrong project or consent")
	}
}

func TestPoolCPUAdmission(t *testing.T) {
	for _, tc := range []struct{ name, source, limit string }{
		{"load above core count", "loadavg", ""},
		{"busy ticks", "ticks", "CPU"},
		{"memory still limits", "loadavg", "memory"},
		{"disk still limits", "loadavg", "disk"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fakePoolBackend(t)
			p := fixturePool(b)
			p.Host.CPU = poolCPU(CPU{LogicalCores: 18, UsagePercent: 100, LoadAverage: []float64{19.8}, Source: tc.source})
			if tc.limit == "memory" {
				p.Host.MemoryBytes = 1
			}
			if tc.limit == "disk" {
				p.Host.DiskBytes = 1
			}
			if err := os.WriteFile(filepath.Join(p.Dir, "settings.json"), []byte(`{"bindings":["fixture"],"vendors":{"poolfake":{"min":0,"max":1}}}`), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			seat, err := p.LeaseForOwner(ctx, agentpool.Request{Member: "fixture", Role: "worker", Task: "review", Repo: p.Dir}, false)
			if err == nil {
				defer b.Stop(context.Background(), seat)
			}
			if tc.limit == "" {
				if err != nil || seat.ID == "" {
					t.Fatalf("expected a live session: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.limit) {
				t.Fatalf("expected %s refusal: %v", tc.limit, err)
			}
		})
	}
}

func TestPrepareChatOwnWaitAndReason(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "fakebashy")
	script := "#!/bin/sh\ncase \"$MODE\" in\nok) exit 0;;\nfail) echo building chat >&2; echo 'go: no Go toolchain found' >&2; exit 1;;\nslow) exec sleep 5;;\nesac\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	env := func(mode string) []string { return []string{"PATH=/bin:/usr/bin", "MODE=" + mode} }
	if err := prepareChat(t.Context(), helper, dir, env("ok"), time.Second); err != nil {
		t.Fatalf("ready helper: %v", err)
	}
	err := prepareChat(t.Context(), helper, dir, env("fail"), time.Second)
	if !errors.Is(err, ErrChatPreparation) || !strings.Contains(err.Error(), "no Go toolchain found") {
		t.Fatalf("failed build must name its reason: %v", err)
	}
	start := time.Now()
	err = prepareChat(t.Context(), helper, dir, env("slow"), 200*time.Millisecond)
	if !errors.Is(err, ErrChatPreparation) || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "preparing, first time only") {
		t.Fatalf("slow build must stop at its own wait and say so: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("own wait not kept: %s", d)
	}
}
