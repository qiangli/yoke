package agentlaunch

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"

	"github.com/qiangli/yoke/pkg/secrets"
)

// RunVendor is the raw vendor launch used by both shortcut front doors.
func RunVendor(tool, agent string, yolo bool, args []string, lookup func(string) string, stdin io.Reader, stdout, stderr io.Writer) int {
	launch, launchErr := Resolve(agent, Options{
		Steer: true, Attended: true, AllowUnsafe: yolo, DryRun: true,
	})
	bin := lookup(tool)
	if bin == "" {
		bin = tool
		if launchErr == nil && strings.TrimSpace(launch.Tool) != "" {
			path, err := EnsureManaged(context.Background(), launch)
			if err != nil {
				fmt.Fprintf(stderr, "bashy %s: %v\n", tool, err)
				return 127
			}
			bin = path
		}
	}
	parent := os.Environ()
	env := secrets.WorkerEnv(launch.Nick, parent, parent, launch.WorkerCredentialNames(), launch.CredentialEnvAliases, stderr)
	return RunPassthrough(bin, args, env, stdin, stdout, stderr)
}

// RunPassthrough runs a command with inherited streams and forwards termination signals.
func RunPassthrough(bin string, args, env []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "bashy: %s: %v\n", bin, err)
		return 127
	}
	stop := ForwardSignals(cmd.Process)
	err := cmd.Wait()
	stop()
	if err == nil {
		return 0
	}
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() >= 0 {
		return exit.ExitCode()
	}
	return 1
}

// ForwardSignals relays interrupt/termination signals to a child process until
// the returned stop function is invoked.
func ForwardSignals(p *os.Process) func() {
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, forwardTermSignals()...)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-signals:
				_ = p.Signal(s)
			case <-done:
				return
			}
		}
	}()
	return func() {
		signal.Stop(signals)
		close(done)
	}
}
