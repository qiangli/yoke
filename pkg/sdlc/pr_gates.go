package sdlc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/shape/contain"
)

// PR gates run ONLY in the sandbox: every gate is contain.Run at
// LevelSandbox, which routes it to `bashy oci run` with the PR checkout as the
// only mount, no network (unless the gate is a Network gate, which gets the
// sandbox network and GOPROXY for module downloads), resource limits, and a
// scrubbed environment carrying no secrets — the evaluator's GITHUB_TOKEN
// never reaches the container or the launcher. Gate commands are data from
// the evaluator's config; the PR reaches a gate only as SDLC_PR_* values,
// never as command text.

const (
	gatePass    = "pass"
	gateFail    = "fail"
	gateError   = "error"   // the sandbox could not run the gate
	gateSkipped = "skipped" // an earlier gate was red
)

// PRGateResult is one gate's evidence.
type PRGateResult struct {
	Name     string `json:"name"`
	Run      string `json:"run"`
	Status   string `json:"status"`
	ExitCode int    `json:"exit_code"`
	Took     string `json:"took,omitempty"`
	Sandbox  string `json:"sandbox,omitempty"` // "oci, network none" | "oci, network <net>"
	Limited  string `json:"limited,omitempty"` // timeout | memory | processes
	Output   string `json:"output,omitempty"`  // tail; failing gates only
	Error    string `json:"error,omitempty"`
}

// prRunContained runs one contained gate. A variable so tests substitute a
// fake gate (and assert the spec) without a container engine.
var prRunContained = contain.Run

// prOCI is contain's BashyOCI with one difference: a Network gate gets the
// configured sandbox network instead of --network=none. Everything else —
// the single mount, the scrubbed -e environment, the limits, the image — is
// BashyOCI's.
type prOCI struct {
	contain.BashyOCI
	Network string // "" = no network
}

func (o prOCI) Argv(dir string, argv, env []string, s contain.Spec) ([]string, error) {
	out, err := o.BashyOCI.Argv(dir, argv, env, s)
	if err != nil || o.Network == "" {
		return out, err
	}
	for i, a := range out {
		if a == "--network=none" {
			out[i] = "--network=" + o.Network
			return out, nil
		}
	}
	return nil, fmt.Errorf("sdlc: bashy oci argv carries no --network=none to replace; fix: rebuild bashy from one tree so pkg/sdlc and pkg/shape/contain agree: `go build ./cmd/yoke`")
}

func (sb PRSandbox) shell() []string {
	if len(sb.Shell) > 0 {
		return sb.Shell
	}
	return []string{"sh", "-c"}
}

func (sb PRSandbox) network() string {
	if n := strings.TrimSpace(sb.Network); n != "" && n != "none" {
		return n
	}
	return "private"
}

func (sb PRSandbox) goproxy() string {
	if p := strings.TrimSpace(sb.GoProxy); p != "" {
		return p
	}
	return "https://proxy.golang.org"
}

func (sb PRSandbox) limits() (uint64, int) {
	mem := uint64(8 << 30)
	if v, err := strconv.ParseUint(strings.TrimSpace(sb.Memory), 10, 64); err == nil && v > 0 {
		mem = v
	}
	pids := 4096
	if sb.Pids > 0 {
		pids = sb.Pids
	}
	return mem, pids
}

// prGateEnv describes the PR to the gates as values, never as command text.
// head is the commit checked out: the PR head pre-merge, the merge commit
// post-merge.
func prGateEnv(number int, base, head, class string, files, apps []string) map[string]string {
	return map[string]string{
		"SDLC_PR_NUMBER": strconv.Itoa(number),
		"SDLC_PR_BASE":   base,
		"SDLC_PR_HEAD":   head,
		"SDLC_PR_CLASS":  class,
		"SDLC_PR_FILES":  strings.Join(files, "\n"),
		"SDLC_PR_APPS":   strings.Join(apps, "\n"),
	}
}

// runPRGates runs the gates in order. Pre-merge it stops at the first red
// gate and records the rest as skipped; with keepGoing (post-merge) it runs
// every gate so each regression is attributed and reported.
func runPRGates(ctx context.Context, pc PRConfig, dir string, prEnv map[string]string, gates []PRGate, keepGoing bool) []PRGateResult {
	sb := pc.Sandbox
	mem, pids := sb.limits()
	// contain resolves the mount's symlinks; resolve here too so the cache
	// paths below are rewritten to the in-container mount.
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	out := make([]PRGateResult, 0, len(gates))
	stop := false
	for _, g := range gates {
		r := PRGateResult{Name: g.Name, Run: g.Run}
		if stop {
			r.Status = gateSkipped
			out = append(out, r)
			continue
		}
		timeout := 30 * time.Minute
		if d, err := time.ParseDuration(strings.TrimSpace(g.Timeout)); err == nil && d > 0 {
			timeout = d
		}
		// Go state lives in a dot-dir of the checkout (the container's only
		// writable mount, rewritten to /work by BashyOCI); `./...` skips it.
		cache := dir + "/.sdlc-cache"
		env := map[string]string{"GOPROXY": "off", "GOPATH": cache + "/gopath", "GOCACHE": cache + "/build", "GOMODCACHE": cache + "/gopath/pkg/mod"}
		for k, v := range prEnv {
			env[k] = v
		}
		oci := prOCI{BashyOCI: contain.BashyOCI{Bin: sb.Bin, Image: sb.Image}}
		r.Sandbox = "oci, network none"
		if g.Network {
			oci.Network = sb.network()
			env["GOPROXY"] = sb.goproxy()
			r.Sandbox = "oci, network " + oci.Network + " (GOPROXY)"
		}
		logf, err := os.CreateTemp("", "sdlc-pr-gate-*.log")
		if err != nil {
			r.Status, r.Error = gateError, err.Error()
			out = append(out, r)
			stop = true
			continue
		}
		started := time.Now()
		res, runErr := prRunContained(ctx, contain.Spec{
			Dir:   dir,
			Argv:  append(append([]string(nil), sb.shell()...), g.Run),
			Level: contain.LevelSandbox,
			OCI:   oci,
			// The gate is opaque to the atlas; the container is the boundary,
			// so the declared effects are everything a build does inside it.
			Cap:         "read,write,exec,net",
			Effects:     []string{"read", "write", "exec", "net"},
			EnvSet:      env,
			MaxRSSBytes: mem,
			MaxProcs:    pids,
			Timeout:     timeout,
			Stdout:      logf,
			Stderr:      logf,
		})
		r.Took = time.Since(started).Round(time.Millisecond).String()
		_ = logf.Close()
		tail := readTail(logf.Name(), 4000)
		_ = os.Remove(logf.Name())
		r.ExitCode, r.Limited = res.ExitCode, res.Limited
		switch {
		case runErr != nil:
			r.Status, r.Error, r.Output = gateError, runErr.Error(), tail
		case res.ExitCode == 0 && res.Limited == "":
			r.Status = gatePass
		default:
			r.Status, r.Output = gateFail, tail
		}
		if r.Status != gatePass && !keepGoing {
			stop = true
		}
		out = append(out, r)
	}
	return out
}

func readTail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return strings.TrimSpace(string(b))
}

// checkoutPRHead checks out the PR head detached in a fresh clone of the base
// repository, refusing if the fetched head is not the head SHA the evaluation
// read (the merge is pinned to that SHA as well). The PR's content is only
// written to disk here; it runs only inside the sandbox.
func checkoutPRHead(ctx context.Context, repo string, pr githubPR) (string, func(), error) {
	return checkoutCommit(ctx, cloneURL(repo, pr.Base.Repo.CloneURL), fmt.Sprintf("pull/%d/head", pr.Number), pr.Head.SHA)
}

// mergeCheckout materialises the merge commit for the post-merge gates. A
// variable so tests use a fake.
var mergeCheckout = func(ctx context.Context, pr PullRequest, mergeCommit string) (string, func(), error) {
	return checkoutCommit(ctx, cloneURL(pr.Repo, pr.CloneURL), "", mergeCommit)
}

func cloneURL(repo, url string) string {
	if u := strings.TrimSpace(url); u != "" {
		return u
	}
	return "https://github.com/" + repo + ".git"
}

// checkoutCommit clones into a fresh temp dir and checks out sha detached,
// fetching refspec first when sha is not on a branch (a PR head).
func checkoutCommit(ctx context.Context, clone, refspec, sha string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "sdlc-pr-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	steps := [][]string{{"clone", "--quiet", "--no-checkout", clone, dir}}
	if refspec != "" {
		steps = append(steps, []string{"-C", dir, "fetch", "--quiet", "origin", refspec})
	}
	steps = append(steps, []string{"-C", dir, "checkout", "--quiet", "--detach", sha})
	for _, args := range steps {
		if err := runGitErr(ctx, "", args...); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	if head := strings.TrimSpace(runGit(dir, "rev-parse", "HEAD")); head != sha {
		cleanup()
		return "", nil, fmt.Errorf("checked-out commit %s is not the evaluated %s (the PR moved); the next tick evaluates the new head", shortSHA(head), shortSHA(sha))
	}
	return dir, cleanup, nil
}
