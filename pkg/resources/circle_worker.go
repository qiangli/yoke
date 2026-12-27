package resources

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/secrets"
)

// StartIn never joins the host chat service. One approved brief goes to
// one isolated process over stdin, without an interactive control socket.
func (b poolBackend) StartIn(ctx context.Context, a dispatch.Agent, r agentpool.Request) (agentpool.Session, error) {
	var s agentpool.Session
	if a.Tool != "codex" || runtime.GOOS != "darwin" || r.Role != "worker" || r.Workspace == "" || r.Brief == "" {
		return s, errors.New("no restricted circle launch for this binding or platform")
	}
	_, tool, model, err := fleet.New().Binding(a.Name)
	if err != nil || tool.Name != a.Tool || model.Name != a.Model {
		return s, errors.New("circle binding changed")
	}
	vendor, _, _, err := agentlaunch.ExecBinary(a.Tool, nil)
	if err != nil {
		return s, err
	}
	exe, err := b.executable()
	if err != nil {
		return s, err
	}
	cmd, closeProxy, err := circleCommand(exe, vendor, model.TargetFor(a.Tool), r, &http.Transport{})
	if err != nil {
		return s, err
	}
	if err = fleet.StartBackground(cmd); err != nil {
		closeProxy()
		return s, err
	}
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		closeProxy()
		_ = stopCircleGroup(cmd.Process.Pid)
		done <- err
	}()
	ident, err := LookupProcessIdentity(ctx, cmd.Process.Pid)
	if err != nil || ident.StartID == "" {
		_ = stopCircleGroup(cmd.Process.Pid)
		return s, errors.New("could not identify contained circle worker")
	}
	// Refuse an unavailable confinement provider or an immediate CLI error.
	select {
	case err = <-done:
		if err != nil {
			return s, fmt.Errorf("contained circle worker: %w", err)
		}
	case <-time.After(300 * time.Millisecond):
	}
	return agentpool.Session{ID: "pool-circle-" + strings.ToLower(rand.Text()), PID: cmd.Process.Pid, StartID: ident.StartID, Agent: a}, nil
}

// Only the local broker sees the dedicated API and repository credentials.
// The child sees a per-run capability and one Seatbelt-allowed loopback port.
// No generic forwarding, ambient proxy, redirect or caller-selected upstream.
func circleCommand(exe, vendor, model string, r agentpool.Request, transport http.RoundTripper) (*exec.Cmd, func(), error) {
	if err := (poolBackend{}).CheckCircleBinding("codex", r.Repo); err != nil {
		return nil, nil, err
	}
	key, token := os.Getenv("BASHY_CIRCLE_OPENAI_KEY"), os.Getenv("BASHY_CIRCLE_GIT_TOKEN")
	bin, err := exec.LookPath(vendor)
	if err != nil {
		return nil, nil, err
	}
	bin, err = filepath.EvalSymlinks(bin)
	if err != nil {
		return nil, nil, err
	}
	fi, err := os.Stat(bin)
	if err != nil || !fi.Mode().IsRegular() || !filepath.IsAbs(bin) {
		return nil, nil, errors.New("circle vendor must be a regular executable")
	}
	dir, err := filepath.EvalSymlinks(r.Workspace)
	if err != nil || !filepath.IsAbs(dir) || dir == "/" {
		return nil, nil, errors.New("invalid circle workspace")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	capability := rand.Text()
	base := "http://" + ln.Addr().String() + "/" + capability

	gateway := &circleGateway{transport, capability, key, token, strings.TrimSuffix(r.Repo, "/"), r.Branch}
	srv := &http.Server{Handler: gateway, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	closeProxy := func() { _ = srv.Close(); (&http.Client{Transport: transport}).CloseIdleConnections() }
	args := []string{"contain", "--provider", "native", "--net", "deny", "--dir", dir, "--ro", bin, "--loopback", strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)}
	env := []string{"PATH=/usr/bin:/bin", "LANG=C", "BASHY_GATEWAY_WORKDIR=" + dir}
	// Never inherit the owner's home, profile, credentials, dynamic loader
	// options, Git helpers, SSH agent or Bashy launch configuration.
	for _, v := range []string{"CODEX_API_KEY=" + capability, "OPENAI_BASE_URL=" + base + "/v1", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=url." + base + "/repo.insteadOf", "GIT_CONFIG_VALUE_0=" + r.Repo} {
		name, _, _ := strings.Cut(v, "=")
		args = append(args, "--env", name)
		env = append(env, v)
	}
	// The outer profile permits only this broker. Git needs that one
	// connection from inside the vendor's workspace sandbox too.
	args = append(args, "--", bin, "--ask-for-approval", "never", "exec", "-c", "sandbox_workspace_write.network_access=true", "--sandbox", "workspace-write", "--model", model, "-")
	cmd := exec.Command(exe, args...)
	cmd.Dir = dir
	cmd.Env = secrets.WorkerEnv("", env, env, []string{"CODEX_API_KEY"}, nil, nil)
	cmd.Stdin = strings.NewReader(r.Brief)
	return cmd, closeProxy, nil
}

func (poolBackend) CheckCircleBinding(tool, repo string) error {
	if tool != "codex" || runtime.GOOS != "darwin" {
		return errors.New("no restricted circle launch for this binding or platform")
	}
	origin, err := url.Parse(repo)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" || origin.Path == "" {
		return errors.New("circle worker needs a credential-free HTTPS origin")
	}
	key, token := os.Getenv("BASHY_CIRCLE_OPENAI_KEY"), os.Getenv("BASHY_CIRCLE_GIT_TOKEN")
	if key == "" || token == "" {
		return errors.New("circle worker requires dedicated API and repository credentials")
	}
	return nil
}
