package weave

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// isolateGatewayBashy gives the resolver a service-shaped environment: a
// narrow PATH, an empty home (no ~/.local/bin), no override, and a seam that
// points at a stand-in program in a private directory.
func isolateGatewayBashy(t *testing.T, standin string) {
	t.Helper()
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OUTPOST_BASHY_BIN", "")
	prev := gatewayBashyExecutable
	gatewayBashyExecutable = func() (string, error) { return standin, nil }
	t.Cleanup(func() { gatewayBashyExecutable = prev })
}

func writeGatewayFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestBashyName(t *testing.T) {
	if got := bashyName("windows"); got != "bashy.exe" {
		t.Fatalf("bashyName(windows) = %q; want bashy.exe", got)
	}
	if got := bashyName("darwin"); got != "bashy" {
		t.Fatalf("bashyName(darwin) = %q; want bashy", got)
	}
	if got := bashyName("linux"); got != "bashy" {
		t.Fatalf("bashyName(linux) = %q; want bashy", got)
	}
}

// A service-started program (PATH=/usr/bin:/bin, no ~/.local/bin) finds the
// bashy installed beside it, the outpost pairing.
func TestResolveGatewayBashyBesideProgram(t *testing.T) {
	dir := t.TempDir()
	standin := filepath.Join(dir, "outpost")
	writeGatewayFile(t, standin, "fixture")
	writeGatewayFile(t, filepath.Join(dir, "bashy"), "fixture")
	isolateGatewayBashy(t, standin)
	got, err := resolveGatewayBashy(gatewayBashyExecutable)
	// TempDir may sit behind a symlink (macOS /var -> /private/var); the
	// sibling follows the stand-in's real location.
	realDir, rerr := filepath.EvalSymlinks(dir)
	if rerr != nil {
		t.Fatal(rerr)
	}
	if err != nil || got != filepath.Join(realDir, "bashy") {
		t.Fatalf("resolveGatewayBashy = %q, %v; want the sibling", got, err)
	}
}

// $OUTPOST_BASHY_BIN is honoured when no sibling exists.
func TestResolveGatewayBashyOverride(t *testing.T) {
	dir := t.TempDir()
	standin := filepath.Join(dir, "outpost")
	writeGatewayFile(t, standin, "fixture")
	override := filepath.Join(t.TempDir(), "bashy")
	writeGatewayFile(t, override, "fixture")
	isolateGatewayBashy(t, standin)
	t.Setenv("OUTPOST_BASHY_BIN", override)
	got, err := resolveGatewayBashy(gatewayBashyExecutable)
	if err != nil || got != override {
		t.Fatalf("resolveGatewayBashy = %q, %v; want the override", got, err)
	}
}

// Bashy nowhere: the error stays loud and names the real fix, not an upgrade.
func TestResolveGatewayBashyMissing(t *testing.T) {
	dir := t.TempDir()
	standin := filepath.Join(dir, "outpost")
	writeGatewayFile(t, standin, "fixture")
	isolateGatewayBashy(t, standin)
	_, err := resolveGatewayBashy(gatewayBashyExecutable)
	if !errors.Is(err, ErrGatewayBashyMissing) {
		t.Fatalf("err = %v; want ErrGatewayBashyMissing", err)
	}
	for _, want := range []string{"bashy executable missing", "OUTPOST_BASHY_BIN", "beside this program"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %q; want it to name %q", err.Error(), want)
		}
	}
}

// The reported case: PATH is the service PATH, and the gate still answers
// because the paired bashy beside the outpost program is found.
func TestPlanGatewayDirectiveAnswersBesideProgram(t *testing.T) {
	dir := t.TempDir()
	standin := filepath.Join(dir, "outpost")
	writeGatewayFile(t, standin, "fixture")
	writeGatewayFile(t, filepath.Join(dir, "bashy"), "#!/bin/sh\nprintf '%s\\n' '{\"group\":\"allow\",\"effects\":[\"read\"],\"plan\":\"\",\"digest\":\"\"}'\n")
	isolateGatewayBashy(t, standin)
	var d gatewayDirective
	d.Verb = "run"
	d.TaskID, d.IdempotencyKey, d.Caller = "t", "k", "c"
	d.Args.Argv = []string{"ls"}
	info, text, exit := planGatewayDirective(context.Background(), d, t.TempDir())
	if exit != 0 || text != "" || info.Group != "allow" || len(info.Effects) != 1 || info.Effects[0] != "read" {
		t.Fatalf("plan = %+v, %q, %d; want the gate's answer", info, text, exit)
	}
}

// With bashy nowhere, the plan fails loudly with the real fix, not "upgrade
// bashy": bashy is only not found.
func TestPlanGatewayDirectiveMissingBashy(t *testing.T) {
	dir := t.TempDir()
	standin := filepath.Join(dir, "outpost")
	writeGatewayFile(t, standin, "fixture")
	isolateGatewayBashy(t, standin)
	var d gatewayDirective
	d.Verb = "run"
	d.TaskID, d.IdempotencyKey, d.Caller = "t", "k", "c"
	d.Args.Argv = []string{"ls"}
	_, text, exit := planGatewayDirective(context.Background(), d, t.TempDir())
	if exit != 126 {
		t.Fatalf("exit = %d; want 126", exit)
	}
	if !strings.Contains(text, "gateway gate unavailable: bashy executable missing") || strings.Contains(text, "upgrade bashy") {
		t.Fatalf("text = %q; want the loud missing-bashy fix without upgrade advice", text)
	}
}

// The run route resolves the same binary: the gate argv's bare name never
// reaches exec on a narrow PATH.
func TestExecuteGatewayDirectiveMissingBashy(t *testing.T) {
	dir := t.TempDir()
	standin := filepath.Join(dir, "outpost")
	writeGatewayFile(t, standin, "fixture")
	isolateGatewayBashy(t, standin)
	var d gatewayDirective
	d.Verb = "run"
	d.TaskID, d.IdempotencyKey, d.Caller = "t", "k", "c"
	d.Args.Argv = []string{"ls"}
	text, exit, _ := executeGatewayDirective(context.Background(), d, t.TempDir())
	if exit != 126 {
		t.Fatalf("exit = %d; want 126", exit)
	}
	if !strings.Contains(text, "bashy executable missing") || !strings.Contains(text, "OUTPOST_BASHY_BIN") {
		t.Fatalf("text = %q; want the loud missing-bashy fix", text)
	}
}
