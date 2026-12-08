package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/procguard"
)

const (
	probeOwnerArg    = "--bashy-internal-probe-owner"
	probeIdleTimeout = 5 * time.Minute
	probeHandoffTime = 10 * time.Second
)

type ownerConfig struct {
	Path        string
	Port        int
	Profile     string
	LibraryPath string
	Idle        time.Duration
}

type ownerReply struct {
	PID     int
	Profile string
	Error   string
}

// A pending launch stays tied to the caller by this pipe. Only an explicit
// acknowledgement transfers responsibility to the shared, idle-limited owner.
type probeHandoff struct{ pipe io.WriteCloser }

func (h *probeHandoff) close() {
	if h != nil {
		_ = h.pipe.Close()
	}
}

func (h *probeHandoff) share() error {
	if h == nil {
		return nil
	}
	if err := json.NewEncoder(h.pipe).Encode(true); err != nil {
		return fmt.Errorf("probe: owner exited during handoff: %w; rerun bashy browser status", err)
	}
	return nil
}

func ownerPath(port int) string { return DefaultUserDataDir(port) + ".lock" }

func touchProbeOwner(endpoint string) {
	if port, err := localProbePort(endpoint); err == nil {
		now := time.Now()
		_ = os.Chtimes(ownerPath(port), now, now)
	}
}

func startProbeOwner(cfg ownerConfig) (*BrowserProcess, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("probe: locate owner executable: %w; run bashy doctor", err)
	}
	cmd := exec.Command(exe, probeOwnerArg)
	cmd.SysProcAttr = browserDetachedSysProcAttr()
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("probe: open owner input: %w; rerun bashy browser status", err)
	}
	handoff := &probeHandoff{in}
	out, err := cmd.StdoutPipe()
	if err != nil {
		handoff.close()
		return nil, fmt.Errorf("probe: open owner output: %w; rerun bashy browser status", err)
	}
	if err := startBrowserDetached(cmd); err != nil {
		handoff.close()
		_ = out.Close()
		return nil, fmt.Errorf("probe: start owner: %w; rerun bashy browser status", err)
	}

	var reply ownerReply
	err = json.NewEncoder(in).Encode(cfg)
	if err == nil {
		err = json.NewDecoder(out).Decode(&reply)
	}
	_ = out.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if err != nil || reply.Error != "" {
		handoff.close()
		<-done
		if reply.Error != "" {
			return nil, fmt.Errorf("probe: %s; run bashy browser status", reply.Error)
		}
		return nil, fmt.Errorf("probe: read launch response: %w; run bashy browser status", err)
	}
	return &BrowserProcess{
		PID: reply.PID, Path: cfg.Path, UserDataDir: reply.Profile,
		done: done, stderr: stderr, handoff: handoff,
	}, nil
}

// Like procguard, the owner re-execs the importing binary. This works for
// both bashy and yoke and does not require a separate installed executable.
func init() {
	if len(os.Args) != 2 || os.Args[1] != probeOwnerArg {
		return
	}
	os.Exit(runProbeOwner(os.Stdin, os.Stdout))
}

func runProbeOwner(input io.Reader, output io.Writer) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	decoder, encoder := json.NewDecoder(input), json.NewEncoder(output)
	var cfg ownerConfig
	if err := decoder.Decode(&cfg); err != nil {
		return 1
	}
	if err := ownProbe(ctx, cfg, decoder, encoder); err != nil {
		_ = encoder.Encode(ownerReply{Error: err.Error()})
		return 1
	}
	return 0
}

func ownProbe(ctx context.Context, cfg ownerConfig, decoder *json.Decoder, encoder *json.Encoder) error {
	path := ownerPath(cfg.Port)
	owner, err := lockfile.TryAcquire(path, lockfile.Holder{Intent: "own browser probe"})
	if err != nil {
		return fmt.Errorf("acquire owner for debugging port %d: %w", cfg.Port, err)
	}
	defer owner.Release()
	if portInUse(cfg.Port) {
		return fmt.Errorf("debugging port %d is already in use", cfg.Port)
	}
	home, _ := os.UserHomeDir()
	profile, ephemeral, createdTemp, err := resolveLaunchProfile(cfg.Port, cfg.Profile, home, runtime.GOOS)
	if err != nil {
		return err
	}
	if createdTemp {
		defer os.RemoveAll(profile)
	}

	cmd := chromeCommand(cfg.Path, cfg.Port, profile, runtime.GOOS, os.Geteuid(), cfg.LibraryPath, ephemeral)
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second
	guard, err := procguard.Arm(cmd)
	if err != nil {
		return fmt.Errorf("guard browser process: %w", err)
	}
	err = cmd.Start()
	guard.Started(err)
	if err != nil {
		return fmt.Errorf("start browser process: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer guard.Disarm()
	if err := encoder.Encode(ownerReply{PID: cmd.Process.Pid, Profile: profile}); err != nil {
		guard.Stop()
		<-done
		return nil
	}

	waitForProbe(ctx, path, cfg.Idle, decoder, guard, done, stderr)
	return nil
}

func waitForProbe(ctx context.Context, path string, idle time.Duration, decoder *json.Decoder,
	guard *procguard.Guard, done <-chan error, stderr *lockedBuffer,
) {
	accepted := make(chan bool, 1)
	go func() {
		var share bool
		err := decoder.Decode(&share)
		accepted <- (err == nil && share)
	}()
	timer := time.NewTimer(probeHandoffTime)
	defer timer.Stop()
	reaped := false
	defer func() {
		if !reaped {
			guard.Stop()
			<-done
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case err := <-done:
			reaped = true
			reportProbeExit(err, stderr)
			return
		case share := <-accepted:
			if !share {
				return
			}
			accepted = nil
			now := time.Now()
			if err := os.Chtimes(path, now, now); err != nil {
				return
			}
			timer.Reset(idle)
		case <-timer.C:
			if accepted != nil {
				return
			}
			info, err := os.Stat(path)
			if err != nil {
				return
			}
			remaining := time.Until(info.ModTime().Add(idle))
			if remaining <= 0 {
				return
			}
			timer.Reset(remaining)
		}
	}
}

func reportProbeExit(err error, stderr *lockedBuffer) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	fmt.Fprint(os.Stderr, stderr.String())
}
