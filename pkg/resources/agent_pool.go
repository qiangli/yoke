package resources

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/llmbudget"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/secrets"
	"github.com/qiangli/yoke/pkg/weave"
)

func poolCPU(cpu CPU) float64 {
	// On hosts without ticks, UsagePercent is a scaled queue length.
	// Use the hardware ceiling there. Only utilization can subtract busy cores.
	cores := float64(cpu.LogicalCores)
	if cpu.Source == "loadavg" {
		return cores
	}
	return cores * (1 - cpu.UsagePercent/100)
}

// OpenAgentPool refreshes readings only. Starting sessions requires an
// explicit reconcile or lease request and owner-selected bindings.
func OpenAgentPool(ctx context.Context) (*agentpool.Pool, error) {
	return AgentPoolOpener(os.Executable)(ctx)
}

// AgentPoolOpener lets standalone adapters locate their parent bashy binary.
func AgentPoolOpener(executable func() (string, error)) func(context.Context) (*agentpool.Pool, error) {
	return func(ctx context.Context) (*agentpool.Pool, error) {
		dir, err := agentpool.DefaultDir()
		if err != nil {
			return nil, err
		}
		p := &agentpool.Pool{Dir: dir, Backend: poolBackend{executable: executable}, Limits: weave.DispatchLimits(ctx)}
		if obs, err := ObserveHost(ctx, HostObserveOptions{}); err == nil && obs != nil && obs.System != nil {
			sys := obs.System
			p.Host.MemoryBytes = sys.Memory.AvailableBytes
			p.Host.CPU = poolCPU(sys.CPU)
			longest := -1
			for _, d := range sys.Disks {
				rel, err := filepath.Rel(d.Mount, dir)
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
		env := os.Environ()
		resolvedKeys := map[string]bool{}
		for _, a := range agents {
			if a.Ephemeral || a.ClonedFrom != "" {
				continue
			}
			_, tool, m, err := cat.Binding(a.Name)
			if err != nil || tool.CLI.Launch.SteerExec == "" {
				continue
			}
			if !cat.AgentActive(a) {
				if a.Base != "" || !tool.Active() || m.Kind != fleet.ModelKindAPI || m.APIKeyRef == "" {
					continue
				}
				ok, seen := resolvedKeys[m.APIKeyRef]
				if !seen {
					_, ok = secrets.ResolveAgentKey(env, m.APIKeyRef)
					resolvedKeys[m.APIKeyRef] = ok
				}
				if !ok {
					continue
				}
			}
			band := a.Band
			if band <= 0 {
				band = m.Band
			}
			quota := q.For(llmbudget.QuotaAccount(m))
			if quota.Lane == "" {
				quota.Lane, _ = llmbudget.LaneForModel(m.Name)
			}
			p.Agents = append(p.Agents, dispatch.Agent{Name: a.Name, MemberID: a.ID, Nick: a.NickName(), Tool: tool.Name, Model: m.Name, Provider: m.Provider, Band: band, Quota: quota})
		}
		weave.DispatchStandings(now, p.Agents)
		return p, nil
	}

}

// ErrChatPreparation identifies a failed helper build before session launch.
var ErrChatPreparation = errors.New("could not prepare chat")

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
	// Only bashy chat sees these flags. Its interactive launch translates
	// the catalog kill-switch, runs ApplyLaunchTrustPreseed in the vendor
	// environment and lets DialogGuard confirm a visible trust choice.
	yolo := agentpool.Yolo(ctx)
	if yolo {
		cmd.Args = append(cmd.Args, "--yolo")
	} else {
		cmd.Args = append(cmd.Args, "--no-yolo")
	}
	// Never pass the requesting manager's lease and instance to a new seat.
	if project := agentpool.TodayProject(ctx); project != "" {
		cmd.Dir = project
	}
	env := cmd.Environ()
	cmd.Env = []string{}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "BASHY_INSTANCE") || strings.HasPrefix(k, "BASHY_SPRINT_") || k == "BASHY_PRINCIPAL" || k == "BASHY_AGENT" || k == "BASHY_AGENT_ID" || k == "WEAVE_AGENT" || k == "WEAVE_CONDUCTOR" || k == "BASHY_MODEL_SESSION" {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	// Join the adapter's build with its own wait before timing readiness.
	// Use the same checkout and cache as the interactive launch.
	if b.command == nil {
		if err := prepareChat(ctx, cmd.Path, cmd.Dir, cmd.Env, chatPrepareWait); err != nil {
			return s, err
		}
	}
	if err := fleet.StartBackground(cmd); err != nil {
		return s, err
	}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- cmd.Wait()
	}()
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
			<-done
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
			c, ok, _ := room.Find(id)
			if !ok || c.ID != id || c.PID <= 1 || !room.PidAlive(c.PID) || !poolConnected(c) {
				continue
			}
			s.PID = c.PID
			settled, gate, err := poolStartup(c.LogPath, yolo)
			if err != nil {
				return s, err
			}
			if gate == agentpty.GateTrust && !yolo {
				return s, fmt.Errorf("%s requires folder trust; retry bashy sprint handoff with --yolo or run bashy fleet pool reconcile --yolo (or set yolo to true in fleet/pool/settings.json)", a.Tool)
			}
			if settled && gate == agentpty.GateNone {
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

// chatPrepareWait bounds the first build of the chat helper, which a cold
// cache makes slow. It is separate from the 30 seconds an agent gets to be
// ready, so a slow build is not reported as a slow agent.
const chatPrepareWait = 10 * time.Minute

// prepareChat runs the chat adapter once so it builds its helper now. The
// error names the reason: the helper's last line of output, or the wait.
func prepareChat(ctx context.Context, path, dir string, env []string, wait time.Duration) error {
	pctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	prepare := exec.CommandContext(pctx, path, "chat", "--help")
	prepare.Dir, prepare.Env = dir, env
	out, err := prepare.CombinedOutput()
	if err == nil {
		return nil
	}
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("%w: stopped while preparing, first time only: %w", ErrChatPreparation, ctx.Err())
	case pctx.Err() != nil:
		return fmt.Errorf("%w: preparing, first time only, took longer than %s: %w", ErrChatPreparation, wait, pctx.Err())
	}
	if lines := strings.Split(strings.TrimSpace(string(out)), "\n"); lines[len(lines)-1] != "" {
		reason := strings.TrimSpace(lines[len(lines)-1])
		if len(reason) > 300 {
			reason = reason[:300] + "…"
		}
		return fmt.Errorf("%w: %s (%w)", ErrChatPreparation, reason, err)
	}
	return fmt.Errorf("%w: %w", ErrChatPreparation, err)
}

// The control socket exists before the first screen. Wait for a draw and
// the same quiet interval as interactive chat. A dialog can stay quiet forever.
func poolStartup(path string, yolo bool) (bool, agentpty.GateKind, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, "", err
	}
	size := st.Size()
	buf := make([]byte, min(size, 8<<10))
	if _, err := f.ReadAt(buf, size-int64(len(buf))); err != nil {
		return false, "", err
	}
	screen := string(buf)
	if i := strings.LastIndex(screen, "\x1b[2J"); i >= 0 {
		screen = screen[i+4:]
	}
	settled := time.Since(st.ModTime()) >= 1200*time.Millisecond && agentpty.ScreenText(screen) != ""
	gate := agentpty.VisibleDialogGate(screen).Kind
	// Line-oriented tools can draw a fresh prompt below the answered
	// dialog without clearing the terminal scrollback.
	if yolo && gate == agentpty.GateTrust {
		rows := strings.TrimRight(screen, "\r\n")
		switch agentpty.ScreenText(rows[strings.LastIndexByte(rows, '\n')+1:]) {
		case ">", "›", "❯":
			gate = agentpty.GateNone
		}
	}
	return settled, gate, nil
}

func poolConnected(c room.Card) bool {
	if !chat.SteerableCard(c) {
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
	c, ok, _ := room.Find(s.ID)
	if !ok || c.ID != s.ID || c.PID != s.PID || !poolConnected(c) {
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
