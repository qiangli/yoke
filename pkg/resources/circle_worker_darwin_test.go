package resources

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
)

func TestCircleWorkerContainment(t *testing.T) {
	exe, err := exec.LookPath("bashy")
	if err != nil {
		t.Skip("integration requires bashy contain")
	}
	root := t.TempDir()
	clone := filepath.Join(root, "clone")
	if err = os.Mkdir(clone, 0700); err != nil {
		t.Fatal(err)
	}
	clone, err = filepath.EvalSymlinks(clone)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"BASHY_FLEET_TOKEN", "BASHY_API_KEY", "BASHY_SPRINT_LEASE_TOKEN", "SSH_AUTH_SOCK", "GITHUB_TOKEN", "OPENAI_API_KEY", "BASHY_CIRCLE_OPENAI_KEY", "BASHY_CIRCLE_GIT_TOKEN", "BASHY_ALLOW_UNSAFE_AGENT_LAUNCH"} {
		t.Setenv(name, "host-canary")
	}
	secret := filepath.Join(root, "private")
	if err = os.WriteFile(secret, []byte("host-canary"), 0600); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(root, "fake-vendor")
	marker := exec.Command("/bin/sleep", "30")
	marker.Env = []string{"HOST_SECRET=host-canary"}
	if err := marker.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = marker.Process.Kill(); _ = marker.Wait() }()
	script := "#!/bin/sh\n" + `{
 pwd -P
 printf '%s\n' "$@"
 /usr/bin/env
 /bin/cat
 /bin/ps eww -p ` + strconv.Itoa(marker.Process.Pid) + ` | /usr/bin/grep -q host-canary && echo LEAK
 /bin/cat ../private && echo LEAK
 echo nope > ../outside && echo ESCAPE
 /usr/bin/git init -q &&
 /usr/bin/git checkout -qb sprint-1/fixture &&
 /usr/bin/git -c user.name=worker -c user.email=worker@example.invalid commit --allow-empty -qm fixture &&
 /usr/bin/git push https://example.invalid/project.git HEAD &&
 echo pushed
 echo finished
 } > trace
 `
	if err = os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	r := agentpool.Request{Branch: "sprint-1/fixture", Workspace: clone, Repo: "https://example.invalid/project.git", Role: "worker", Brief: "work in the clone"}
	bare := filepath.Join(root, "bare")
	if err := exec.Command("git", "init", "--bare", "-q", bare).Run(); err != nil {
		t.Fatal(err)
	}
	// Use real Git framing with an offline origin outside the sandbox.
	transport := circleTransport(func(req *http.Request) (*http.Response, error) {
		args := []string{"receive-pack", "--stateless-rpc"}
		var b bytes.Buffer
		kind := "result"
		if req.Method == "GET" {
			args = append(args, "--advertise-refs")
			kind = "advertisement"
			b.WriteString("001f# service=git-receive-pack\n0000")
		}
		c := exec.Command("git", append(args, bare)...)
		c.Stdin, c.Stdout = req.Body, &b
		if err := c.Run(); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/x-git-receive-pack-" + kind}}, Body: io.NopCloser(&b)}, nil
	})
	cmd, closeProxy, err := circleCommand(exe, fake, "fixture", r, transport)
	if err != nil {
		t.Fatal(err)
	}
	defer closeProxy()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	trace, err := os.ReadFile(filepath.Join(clone, "trace"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(trace)
	if !strings.Contains(got, "pushed") || exec.Command("git", "-C", bare, "rev-parse", "--verify", "refs/heads/"+r.Branch).Run() != nil {
		t.Errorf("push failed %s", out)
	}
	for _, bad := range []string{"host-canary", "bypass", "danger-full-access", "SSH_AUTH_SOCK=", "LEAK", "ESCAPE", "BASHY_FLEET_TOKEN="} {
		if strings.Contains(got, bad) {
			t.Errorf("vendor received forbidden data %q", bad)
		}
	}
	if !strings.HasPrefix(got, clone+"\n") || !strings.Contains(got, "--sandbox\nworkspace-write\n") || !strings.Contains(got, r.Brief) || !strings.Contains(got, "finished") {
		t.Fatal("wrong cwd, sandbox or stdin")
	}
	if _, err = os.Stat(filepath.Join(root, "outside")); !os.IsNotExist(err) {
		t.Fatal("wrote outside the clone")
	}
}
func TestCircleRejectsUnknownBinding(t *testing.T) {
	if _, err := (poolBackend{}).StartIn(t.Context(), dispatch.Agent{Tool: "unrestricted"}, agentpool.Request{Role: "worker", Brief: "fixture", Workspace: t.TempDir()}); err == nil {
		t.Fatal("unrestricted binding started")
	}
}

func TestCircleStopGroup(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	cmd := exec.Command("/bin/sh", "-c", "sleep 30 & wait")
	if err := fleet.StartBackground(cmd); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	defer syscall.Kill(-pid, syscall.SIGKILL)
	go cmd.Wait()
	ident, err := LookupProcessIdentity(t.Context(), pid)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := (poolBackend{}).Stop(t.Context(), agentpool.Session{ID: "pool-circle-fixture", PID: pid, StartID: ident.StartID}); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if syscall.Kill(-pid, 0) == syscall.ESRCH {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("circle child still running")
}
