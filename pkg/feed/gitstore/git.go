// Package gitstore provides Git operations shared by the transport and storage tools.
package gitstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/qiangli/yoke/external/gitscm"
)

// VerifyCommand describes the transport's diagnostic entry point.
func VerifyCommand(address string) string {
	return "bashy profile storage verify --address '" + strings.ReplaceAll(address, "'", "'\\''") + "'"
}

// Bin names the git executable the store runs: the one bashy provisions
// (MinGit on Windows, which is never on PATH) or the platform git. It is a
// variable so a test can point it at a fake.
var Bin = gitscm.Path

func gitBin() (string, error) {
	name := Bin()
	if filepath.IsAbs(name) {
		return name, nil
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	fix := "install git with this system's package manager"
	if runtime.GOOS == "windows" {
		fix = "provision it with bashy git-scm --version"
	}
	return "", fmt.Errorf("git-store-no-git: no git executable on this host; %s, then retry", fix)
}

// platformArgs adds what one system needs for every store command. A stored
// message lives at rooms/<room>/msg/<id>.json under the clone, and both ids
// are long hashes: on Windows that passes the 260-character path limit and
// Git for Windows refuses it ("Filename too long") unless long paths are on.
func platformArgs(goos string, args []string) []string {
	if goos != "windows" {
		return args
	}
	return append([]string{"-c", "core.longpaths=true"}, args...)
}

// Run executes Git without shell interpretation.
func Run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return run(ctx, os.Environ(), nil, dir, args...)
}

func run(ctx context.Context, env []string, redact *strings.Replacer, dir string, args ...string) ([]byte, error) {
	bin, err := gitBin()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, platformArgs(runtime.GOOS, args)...)
	cmd.Env = append(env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if dir != "" {
		cmd.Dir = dir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := runOwned(ctx, cmd); err != nil {
		out := strings.TrimSpace(stdout.String() + "\n" + stderr.String())
		if out == "" {
			out = err.Error()
		}
		if redact != nil {
			out = redact.Replace(out)
		}
		return nil, fmt.Errorf("feed: git %s: %s", strings.Join(args, " "), out)
	}
	return stdout.Bytes(), nil
}

// Probe clones and fetches the store. With write enabled it pushes an
// empty commit to the same branch that carries messages, then fetches it into
// a fresh clone. No repair artifacts are left in the store's file tree.
func Probe(ctx context.Context, remote string, write bool, file string) (branch, step string, err error) {
	dir, err := os.MkdirTemp("", "bashy-circle-store-")
	if err != nil {
		return "", "address", err
	}
	defer os.RemoveAll(dir)

	checkout := filepath.Join(dir, "probe")
	branch, err = cloneAndFetch(ctx, remote, checkout)
	if err != nil {
		return "", gitProbeReadStep(err), err
	}
	if file != "" {
		if err := inspectFile(ctx, checkout, branch, file); err != nil {
			return branch, "stored file", err
		}
	}
	if !write {
		return branch, "", nil
	}
	if refExists(ctx, checkout, "origin/"+branch) {
		if _, err := Run(ctx, checkout, "reset", "--soft", "origin/"+branch); err != nil {
			return branch, "address", err
		}
		// Preserve the existing tree without a checkout.
		if _, err := Run(ctx, checkout, "read-tree", "HEAD"); err != nil {
			return branch, "address", err
		}
	}
	if _, err := Run(ctx, checkout, "-c", "user.name=Bashy Storage", "-c", "user.email=storage@example.invalid",
		"-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "Verify circle storage access"); err != nil {
		return branch, "credential", err
	}
	if _, err := RunRemote(ctx, remote, checkout, "push", "origin", "HEAD:refs/heads/"+branch); err != nil {
		return branch, "credential", err
	}
	commit, err := Run(ctx, checkout, "rev-parse", "HEAD")
	if err != nil {
		return branch, "address", err
	}

	pull := filepath.Join(dir, "pull")
	if _, err := cloneAndFetch(ctx, remote, pull); err != nil {
		return branch, gitProbeReadStep(err), err
	}
	_, err = Run(ctx, pull, "merge-base", "--is-ancestor", strings.TrimSpace(string(commit)), "origin/"+branch)
	if err != nil {
		return branch, "address", err
	}
	return branch, "", nil
}

// Git includes paths and URLs in its errors. Only a status in an HTTP
// diagnostic describes the response.
var gitHTTPStatus = regexp.MustCompile(`\b(?:requested url returned error:|http) (401|403|404)\b`)

func gitProbeReadStep(err error) string {
	message := strings.ToLower(err.Error())
	status := gitHTTPStatus.FindStringSubmatch(message)
	if strings.Contains(message, "repository not found") || (status != nil && status[1] == "404") {
		return "address or credential"
	}
	if status != nil {
		return "credential"
	}
	for _, marker := range []string{"authentication", "credential", "access denied", "permission denied"} {
		if strings.Contains(message, marker) {
			return "credential"
		}
	}
	return "address"
}

func cloneAndFetch(ctx context.Context, remote, dir string) (string, error) {
	if _, err := RunRemote(ctx, remote, "", "clone", "--no-checkout", "--", remote, dir); err != nil {
		return "", err
	}
	branch, err := Run(ctx, dir, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return "", err
	}
	_, err = RunRemote(ctx, remote, dir, "fetch", "--prune", "origin")
	return strings.TrimSpace(string(branch)), err
}

func refExists(ctx context.Context, dir, ref string) bool {
	_, err := Run(ctx, dir, "rev-parse", "--verify", "--quiet", ref)
	return err == nil
}

// inspectFile validates the stored envelope without printing message text.
// The receiving host can still refuse a valid envelope against its local roster.
func inspectFile(ctx context.Context, dir, branch, file string) error {
	rooms, room, msg, name, ok := messagePath(file)
	if !ok || rooms != "rooms" || msg != "msg" {
		return fmt.Errorf("expected a path of the form rooms/ROOM/msg/MESSAGE.json")
	}
	ref := "refs/remotes/origin/" + branch + ":" + file
	sizeText, err := Run(ctx, dir, "cat-file", "-s", ref)
	if err != nil {
		return fmt.Errorf("the file is absent or unreadable at the remote branch head")
	}
	size, err := strconv.Atoi(strings.TrimSpace(string(sizeText)))
	if err != nil || size > 2*1024*1024 {
		return fmt.Errorf("the stored envelope exceeds the message size limit")
	}
	data, err := Run(ctx, dir, "cat-file", "blob", ref)
	if err != nil {
		return fmt.Errorf("the store entry is not a message blob")
	}
	var envelope struct {
		ID     string   `json:"id"`
		RoomID string   `json:"room_id"`
		From   string   `json:"from"`
		Roster []string `json:"roster"`
		Body   string   `json:"body"`
		Kind   string   `json:"kind"`
	}
	if json.Unmarshal(data, &envelope) != nil || envelope.ID+".json" != name || envelope.RoomID != room ||
		strings.TrimSpace(envelope.Body) == "" || envelope.Kind != "" && envelope.Kind != "message" {
		return fmt.Errorf("the stored envelope is invalid")
	}
	if !slices.ContainsFunc(envelope.Roster, func(seat string) bool { return strings.EqualFold(seat, envelope.From) }) {
		return fmt.Errorf("the sender has no seat in the stored envelope roster")
	}
	return nil
}

func messagePath(path string) (rooms, room, msg, file string, ok bool) {
	parts := strings.Split(path, "/")
	if len(parts) != 4 || !filepath.IsLocal(filepath.FromSlash(path)) {
		return "", "", "", "", false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, ":\\") {
			return "", "", "", "", false
		}
	}
	return parts[0], parts[1], parts[2], parts[3], strings.HasSuffix(parts[3], ".json")
}
