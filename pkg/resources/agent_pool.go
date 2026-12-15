package resources

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/llmbudget"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/weave"
)

// OpenAgentPool refreshes readings only. Starting sessions requires an
// explicit reconcile or lease request and owner-selected bindings.
func OpenAgentPool(ctx context.Context) (*agentpool.Pool, error) {
	return AgentPoolOpener(os.Executable)(ctx)
}

// AgentPoolOpener lets standalone adapters locate their parent bashy binary.
func AgentPoolOpener(executable func() (string, error)) func(context.Context) (*agentpool.Pool, error) {
	return func(ctx context.Context) (*agentpool.Pool, error) {
		home := os.Getenv("BASHY_HOME")
		if home == "" {
			h, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			home = filepath.Join(h, ".bashy")
		}
		p := &agentpool.Pool{Dir: filepath.Join(home, "fleet", "pool"), Backend: poolBackend{executable: executable}, Limits: weave.DispatchLimits(ctx)}
		if obs, err := ObserveHost(ctx, HostObserveOptions{}); err == nil && obs != nil && obs.System != nil {
			sys := obs.System
			p.Host.MemoryBytes = sys.Memory.AvailableBytes
			p.Host.CPU = float64(sys.CPU.LogicalCores) * (1 - sys.CPU.UsagePercent/100)
			longest := -1
			for _, d := range sys.Disks {
				rel, err := filepath.Rel(d.Mount, home)
				if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && len(d.Mount) > longest {
					p.Host.DiskBytes = d.FreeBytes
					longest = len(d.Mount)
				}
			}
			p.Host.Measured = longest >= 0 && sys.Memory.TotalBytes > 0 && sys.CPU.LogicalCores > 0
		}
		cat := fleet.New()
		agents, _ := cat.Agents()
		now := time.Now()
		q := dispatch.Snapshot(ctx, now)
		for _, a := range agents {
			if a.Ephemeral || a.ClonedFrom != "" || !cat.AgentActive(a) {
				continue
			}
			_, tool, m, err := cat.Binding(a.Name)
			if err != nil || tool.CLI.Launch.SteerExec == "" {
				continue
			}
			band := a.Band
			if band <= 0 {
				band = m.Band
			}
			quota := q.For(llmbudget.QuotaAccount(m))
			if quota.Lane == "" {
				quota.Lane, _ = llmbudget.LaneForModel(m.Name)
			}
			p.Agents = append(p.Agents, dispatch.Agent{Name: a.Name, Tool: tool.Name, Model: m.Name, Provider: m.Provider, Band: band, Quota: quota})
		}
		weave.DispatchStandings(now, p.Agents)
		return p, nil
	}

}

type poolBackend struct {
	executable func() (string, error)
	command    func(string) *exec.Cmd
}

func (b poolBackend) Start(ctx context.Context, a dispatch.Agent) (agentpool.Session, error) {
	var s agentpool.Session
	cat := fleet.New()
	id := "pool-" + strings.ToLower(rand.Text()[:16])
	clone, err := cat.CloneAgent(a.Name, id, true, "fleet pool")
	if err != nil {
		return s, err
	}
	if err := cat.SaveAgent(clone); err != nil {
		return s, err
	}
	ready := false
	defer func() {
		if !ready {
			_ = cat.RemoveAgent(id)
		}
	}()
	var cmd *exec.Cmd
	if b.command != nil {
		cmd = b.command(id)
	} else {
		exe, err := b.executable()
		if err != nil {
			return s, err
		}
		cmd = exec.Command(exe, "chat", "-i", "--agent", id)
	}
	// Never pass the requesting manager's lease and instance to a new seat.
	env := cmd.Environ()
	cmd.Env = []string{}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "BASHY_INSTANCE") || strings.HasPrefix(k, "BASHY_SPRINT_") || k == "BASHY_AGENT" || k == "BASHY_AGENT_ID" || k == "WEAVE_AGENT" || k == "WEAVE_CONDUCTOR" || k == "BASHY_MODEL_SESSION" {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	if err := fleet.StartBackground(cmd); err != nil {
		return s, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	s = agentpool.Session{ID: id, PID: cmd.Process.Pid, Agent: a}
	defer func() {
		if !ready {
			// The launcher may run chat as a child process; stop that holder
			// too, or the session outlives the failed start untracked.
			if c, ok, _ := room.Find(id); ok && c.PID > 1 && c.PID != cmd.Process.Pid {
				if proc, err := os.FindProcess(c.PID); err == nil {
					_ = proc.Kill()
					_ = proc.Release()
				}
			}
			_ = stopCircleGroup(cmd.Process.Pid)
			_ = cmd.Process.Kill()
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return s, fmt.Errorf("waiting for steerable %s: %w", id, ctx.Err())
		case err := <-done:
			return s, fmt.Errorf("chat %s exited before readiness (%v)", id, err)
		case <-time.After(100 * time.Millisecond):
			// bashy runs chat as a separate adapter process under the
			// launcher, so the session's holder is the PID on the card minted
			// for this id, not always the PID started here.
			if c, ok, _ := room.Find(id); ok && c.ID == id && c.PID > 1 && room.PidAlive(c.PID) {
				s.PID = c.PID
			}
			if poolReady(s) {
				ident, err := LookupProcessIdentity(ctx, s.PID)
				if err != nil {
					return s, err
				}
				s.StartID = ident.StartID
				ready = true
				return s, nil
			}
		}
	}
}
func poolReady(s agentpool.Session) bool {
	c, ok, _ := room.Find(s.ID)
	if !ok || c.ID != s.ID || c.PID != s.PID || !chat.SteerableCard(c) {
		return false
	}
	fi, err := os.Stat(c.CtlSock)
	return err == nil && fi.Mode()&os.ModeSocket != 0
}

// Gone reports that the session's holder has exited, or that its PID now
// belongs to another process.
func (poolBackend) Gone(s agentpool.Session) bool {
	if !room.PidAlive(s.PID) {
		return true
	}
	ident, err := LookupProcessIdentity(context.Background(), s.PID)
	return err == nil && s.StartID != "" && ident.StartID != s.StartID
}
func (poolBackend) Probe(ctx context.Context, s agentpool.Session) error {
	if !poolReady(s) {
		return fmt.Errorf("session unavailable")
	}
	status, _ := chat.ProbeAgent(ctx, s.Agent.Name, 30*time.Second)
	if !status.OK() {
		return fmt.Errorf("headless probe: %s", status)
	}
	return nil
}
func (poolBackend) Stop(ctx context.Context, s agentpool.Session) error {
	cat := fleet.New()
	clone, exists := cat.Agent(s.ID)
	if !strings.HasPrefix(s.ID, "pool-") || exists && (!clone.Ephemeral || clone.ClonedFrom != s.Agent.Name) {
		return fmt.Errorf("not a pool clone: %s", s.ID)
	}
	if room.PidAlive(s.PID) {
		ident, err := LookupProcessIdentity(ctx, s.PID)
		if err != nil {
			return err
		}
		if ident.StartID == s.StartID && s.StartID != "" {
			proc, err := os.FindProcess(s.PID)
			if err != nil {
				return err
			}
			defer proc.Release()
			if strings.HasPrefix(s.ID, "pool-circle-") {
				err = stopCircleGroup(s.PID)
			} else {
				err = proc.Signal(os.Interrupt)
			}
			if err != nil {
				return err
			}
			// A first exit in a new home can wait on a cold adapter build.
			deadline := time.Now().Add(30 * time.Second)
			for room.PidAlive(s.PID) {
				if time.Now().After(deadline) {
					return fmt.Errorf("waiting for %s to exit", s.ID)
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
	}
	if exists {
		return cat.RemoveAgent(s.ID)
	}
	return nil
}
