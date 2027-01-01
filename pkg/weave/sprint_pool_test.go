package weave

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/dispatch"
)

type managerBackend struct {
	t       *testing.T
	started int
	stopped string
}

func (b *managerBackend) Start(context.Context, dispatch.Agent) (agentpool.Session, error) {
	b.started++
	seedLiveAgent(b.t, fmt.Sprintf("manager-%d", b.started))
	return agentpool.Session{ID: fmt.Sprintf("manager-%d", b.started)}, nil
}
func (*managerBackend) Probe(context.Context, agentpool.Session) error { return nil }
func (b *managerBackend) Stop(_ context.Context, s agentpool.Session) error {
	b.stopped = s.ID
	return nil
}

func TestSprintPoolHandoff(t *testing.T) {
	for _, mode := range []string{"warm", "cold", "idle"} {
		t.Run(mode, func(t *testing.T) {
			mustStoryRoot(t)
			scorecardEndFixture(t)
			t.Setenv("BASHY_ASK_DIR", t.TempDir())
			t.Setenv("BASHY_COORD_DIR", t.TempDir())
			b := &managerBackend{t: t}
			p := &agentpool.Pool{Dir: t.TempDir(), Backend: b, Host: agentpool.Host{Measured: true, CPU: 2, MemoryBytes: 4 << 30, DiskBytes: 4 << 30}, Agents: []dispatch.Agent{{Name: "builder", Tool: "fixture", Band: 4}}}
			handoff := func(to string) error {
				cmd := NewSprintCmd(WithSprintPool(func(context.Context) (*agentpool.Pool, error) { return p, nil }))
				var buf bytes.Buffer
				cmd.SetOut(&buf)
				cmd.SetErr(&buf)
				args := []string{"handoff", "1", "--to", to, "-m", "fixture"}
				if to == "band:L4" {
					args = append(args, "--yolo", "--reviewer", "Ada", "--vendor", "fixture")
				}
				cmd.SetArgs(args)
				if err := cmd.ExecuteContext(t.Context()); err != nil {
					return fmt.Errorf("%w %s", err, buf.String())
				}
				return nil
			}
			if mode == "idle" {
				for range 2 {
					if err := handoff("band:L4"); err == nil {
						t.Fatal("accepted idle handoff")
					}
				}
				pending, err := ask.PendingApprovals()
				if err != nil || len(pending) != 1 || !pending[0].IsNeed() {
					t.Fatalf("want one owner decision, got %+v %v", pending, err)
				}
				n := pending[0].Approval.Need
				if n.Kind != ask.NeedDecision || n.Route != ask.RouteHuman || !strings.Contains(n.Title, "bashy fleet pool bind builder") || b.started != 0 {
					t.Fatalf("idle decision: %+v", n)
				}
				return
			}
			minWarm := 0
			if mode == "warm" {
				minWarm = 1
			}
			cfg := fmt.Sprintf(`{"yolo":true,"bindings":["builder"],"total":1,"vendors":{"fixture":{"min":%d,"max":1}}}`, minWarm)
			if err := os.WriteFile(filepath.Join(p.Dir, "settings.json"), []byte(cfg), 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "warm" {
				if _, err := p.Reconcile(t.Context()); err != nil || b.started != 1 {
					t.Fatal(err, b.started)
				}
			}
			// A protected binding cannot be selected from either warm or cold
			// inventory, even if the other qualified member is not enabled.
			oldRoles := bus.HostRoles
			t.Cleanup(func() { bus.HostRoles = oldRoles })
			bus.HostRoles = func() []bus.HostRole { return []bus.HostRole{{Label: "assistant", Holder: "builder"}} }
			p.Agents = append(p.Agents, dispatch.Agent{Name: "disabled", Tool: "fixture", Band: 4})
			if err := handoff("band:L4"); err == nil || b.started != minWarm {
				t.Fatalf("protected %s manager: %v, started %d", mode, err, b.started)
			}
			p.Agents = p.Agents[:1]
			bus.HostRoles = oldRoles
			if err := handoff("band:L4"); err != nil {
				t.Fatal(err)
			}
			s, err := sprintOwnerSnapshot(1)
			if err != nil || s.PoolLease == "" || !strings.HasPrefix(s.Continuity, "to manager-1:") || s.Reviewer != "Ada" || b.started != 1 {
				t.Fatal(s, err, b.started)
			}
			sessions, err := p.Sessions()
			if err != nil || len(sessions) != 1 || sessions[0].Lease != s.PoolLease || sessions[0].Request.Role != "manager" || sessions[0].Request.Sprint != 1 {
				t.Fatal(sessions, err)
			}
			err = handoff("band:L4")
			if err == nil {
				t.Fatal("overbooked")
			}
			for _, want := range []string{"cap 1", "manager-1", "bashy fleet pool status"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("missing %q in %v", want, err)
				}
			}
			if pending, err := ask.PendingApprovals(); err != nil || len(pending) != 0 {
				t.Fatal(pending, err)
			}
			t.Setenv("WEAVE_CONDUCTOR", "manager-1")
			t.Setenv(sprintLeaseTokenEnv, "")
			if out, code := runSprint(t, "take", "1", "--owner", "manager-1"); code != 0 {
				t.Fatal(out)
			}
			t.Setenv(sprintLeaseTokenEnv, readSprintLeaseToken(1, "manager-1"))
			withSprintOwnerStopper(t, func(_ context.Context, r SprintOwnerRequest) error {
				t.Fatalf("handoff stopped %s", r.Owner)
				return nil
			})
			if err := handoff("Ada"); err != nil {
				t.Fatal(err)
			}
			s, err = sprintOwnerSnapshot(1)
			if err != nil || s.PoolLease != sessions[0].Lease || b.stopped != "" {
				t.Fatal(s, err, b.stopped)
			}
			t.Setenv("WEAVE_CONDUCTOR", "Ada")
			t.Setenv(sprintLeaseTokenEnv, "")
			if out, code := runSprint(t, "take", "1", "--owner", "Ada"); code != 0 {
				t.Fatal(out)
			}
			if err := handoff("manager-1"); err != nil {
				t.Fatal(err)
			}
			posts, err := bus.Posts()
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, post := range posts {
				if post.To == "manager-1" && strings.Contains(post.Body, "handoff: fixture") {
					count++
				}
			}
			if count != 2 || b.stopped != "" {
				t.Fatalf("handoff deliveries=%d, stopped=%s", count, b.stopped)
			}
		})
	}
}

func TestSprintPoolHandoffRefusesUnboundVendor(t *testing.T) {
	mustStoryRoot(t)
	scorecardEndFixture(t)
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv("BASHY_COORD_DIR", t.TempDir())
	b := &managerBackend{t: t}
	p := &agentpool.Pool{
		Dir:     t.TempDir(),
		Backend: b,
		Host:    agentpool.Host{Measured: true, CPU: 2, MemoryBytes: 4 << 30, DiskBytes: 4 << 30},
		Agents: []dispatch.Agent{
			{Name: "agy-gemini4-carbon", Tool: "agy", Band: 4},
			{Name: "zcode-glm-5.3", Tool: "zcode", Band: 4},
		},
	}
	cfg := `{"yolo":true,"bindings":["agy-gemini4-carbon"],"total":4,"vendors":{"agy":{"min":0,"max":1}}}`
	if err := os.WriteFile(filepath.Join(p.Dir, "settings.json"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := NewSprintCmd(WithSprintPool(func(context.Context) (*agentpool.Pool, error) { return p, nil }))
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"handoff", "1", "--to", "band:L4", "--vendor", "zcode", "--reviewer", "Ada", "--yolo", "-m", "sprint brief"})
	err := cmd.ExecuteContext(t.Context())
	if err == nil {
		t.Fatalf("expected refusal when vendor zcode has no enabled pool binding; output=%s", buf.String())
	}
	got := err.Error() + " " + buf.String()
	for _, want := range []string{`no enabled pool binding for vendor "zcode"`, "bashy fleet pool bind zcode-glm-5.3"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %s", want, got)
		}
	}
	if b.started != 0 {
		t.Fatalf("started %d sessions on refused vendor handoff", b.started)
	}
	s, snapErr := sprintOwnerSnapshot(1)
	if snapErr != nil || s.PoolLease != "" {
		t.Fatalf("sprint state mutated on refused vendor handoff: lease=%q err=%v", s.PoolLease, snapErr)
	}
}

func TestSprintPoolHandoffToMember(t *testing.T) {
	mustStoryRoot(t)
	scorecardEndFixture(t)
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv("BASHY_COORD_DIR", t.TempDir())
	b := &managerBackend{t: t}
	p := &agentpool.Pool{Dir: t.TempDir(), Backend: b, Host: agentpool.Host{Measured: true, CPU: 2, MemoryBytes: 4 << 30, DiskBytes: 4 << 30}, Agents: []dispatch.Agent{
		{Name: "builder", MemberID: "m-1", Nick: "Bea", Tool: "fixture", Band: 4},
		{Name: "other", MemberID: "m-2", Nick: "Oz", Tool: "fixture", Band: 5},
	}}
	if err := os.WriteFile(filepath.Join(p.Dir, "settings.json"), []byte(`{"bindings":["builder"],"vendors":{"fixture":{"max":1}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	handoff := func(args ...string) error {
		cmd := NewSprintCmd(WithSprintPool(func(context.Context) (*agentpool.Pool, error) { return p, nil }))
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs(append([]string{"handoff", "1", "-m", "fixture"}, args...))
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			return fmt.Errorf("%w %s", err, buf.String())
		}
		return nil
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--to", "member:Bea", "--yolo"}, "--reviewer"},
		{[]string{"--to", "member:", "--reviewer", "Ada", "--yolo"}, "bashy agent roster"},
		{[]string{"--to", "member:Oz", "--reviewer", "Ada", "--yolo"}, "bashy fleet pool bind other"},
		{[]string{"--to", "member:Bea", "--reviewer", "Ada", "--vendor", "fixture"}, "--to band:L4"},
	} {
		if err := handoff(tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v: %v, want %q", tc.args, err, tc.want)
		}
	}
	if b.started != 0 {
		t.Fatal("a refused handoff started a session")
	}
	// A nick and a member ID must not bypass the same guard as a direct name.
	oldRoles := bus.HostRoles
	t.Cleanup(func() { bus.HostRoles = oldRoles })
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "assistant", Holder: "builder"}, {Label: "steward", Holder: "other"}}
	}
	for _, name := range []string{"member:builder", "member:Bea", "member:m-1", "member:other", "band:L4"} {
		want := "explicit request"
		if name == "band:L4" {
			want = "no independent manager"
		}
		if err := handoff("--to", name, "--reviewer", "Ada", "--yolo"); err == nil || !strings.Contains(err.Error(), want) || b.started != 0 {
			t.Fatalf("protected %s, started %d: %v", name, b.started, err)
		}
	}
	bus.HostRoles = oldRoles
	if err := handoff("--to", "member:bea", "--reviewer", "Ada", "--yolo"); err != nil {
		t.Fatal(err)
	}
	s, err := sprintOwnerSnapshot(1)
	sessions, serr := p.Sessions()
	if err != nil || serr != nil || len(sessions) != 1 || s.PoolLease != sessions[0].Lease || !strings.HasPrefix(s.Continuity, "to manager-1:") {
		t.Fatal(s, sessions, err, serr)
	}
	if r := sessions[0].Request; r.Member != "m-1" || r.Role != "manager" || r.Sprint != 1 {
		t.Fatalf("lease request: %+v", r)
	}
}
