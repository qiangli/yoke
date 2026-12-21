package gomod

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/qiangli/coreutils/pkg/weavecli"
)

// RunGo runs the toolchain GoCommand names, in the environment it gives, with
// no go on PATH: `bashy mod` on a host whose only go is `bashy go` (todo
// 4fb11a04, "exec: go: executable file not found in $PATH").
func TestRunGoUsesGoCommandNotPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh script stands in for go")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "provisioned-go")
	write(t, fake, "#!/bin/sh\necho \"$*|$GOWORK|$FROM_GOCOMMAND\"\n")
	if err := os.Chmod(fake, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir()) // no go here
	old := GoCommand
	t.Cleanup(func() { GoCommand = old })
	GoCommand = func(context.Context) (string, []string, error) {
		return fake, append(os.Environ(), "FROM_GOCOMMAND=yes"), nil
	}
	out, err := RunGo(context.Background(), dir, pinnedEnv, "mod", "tidy")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "mod tidy|off|yes" {
		t.Fatalf("ran %q, want the GoCommand toolchain with its env and the pinned env", got)
	}

	GoCommand = func(context.Context) (string, []string, error) { return "", nil, errors.New("offline") }
	if _, err := RunGo(context.Background(), dir, nil, "version"); err == nil || !strings.Contains(err.Error(), "bashy go version") {
		t.Fatalf("a provisioning failure must say how to check it: %v", err)
	}
}

// --only NAME also selects NAME's nested modules: `--only yoke` left
// yoke/pkg/core and the other nested yoke modules stale.
func TestOnlyMatchCoversNestedModules(t *testing.T) {
	only := map[string]bool{"yoke": true}
	for _, c := range []struct {
		path, name string
		want       bool
	}{
		{"github.com/qiangli/yoke", "yoke", true},
		{"github.com/qiangli/yoke/pkg/core", "yoke/pkg/core", true},
		{"github.com/qiangli/yoke/external/go-billy", "yoke/external/go-billy", true},
		{"github.com/qiangli/yokel", "yokel", false},
		{"github.com/qiangli/outpost", "outpost", false},
	} {
		if got := onlyMatch(only, c.path, c.name); got != c.want {
			t.Errorf("onlyMatch(yoke, %s, %s) = %v, want %v", c.path, c.name, got, c.want)
		}
	}
	if !onlyMatch(map[string]bool{"github.com/qiangli/yoke": true}, "github.com/qiangli/yoke/pkg/llmgw", "yoke/pkg/llmgw") {
		t.Error("a module path selects its nested modules too")
	}
	if !onlyMatch(nil, "any", "any") {
		t.Error("no --only selects everything")
	}
}

// A nested module that go.work does not use (bashy/optional) still pins
// siblings: drift and sync take it from its own go.mod instead of refusing
// with "is not a module of go.work".
func TestNestedModuleOutsideUseList(t *testing.T) {
	root, ws := fixture(t)
	nested := filepath.Join(root, "a", "optional")
	write(t, filepath.Join(nested, "go.mod"), "module example.com/a/optional\n\ngo 1.24\n\nrequire example.com/b v0.0.0-20260101000000-"+oldRevB+"\n")
	if ws.Module(nested) != nil {
		t.Fatal("fixture: the nested module must not be in the use list")
	}
	m, err := ws.LoadModule(nested)
	if err != nil || m == nil || m.Path != "example.com/a/optional" {
		t.Fatalf("LoadModule = %+v, %v", m, err)
	}
	var stale bool
	for _, d := range ws.Drift(m, fakeGit(root)) {
		if d.Sibling == "example.com/b" && d.State == Stale {
			stale = true
		}
	}
	if !stale {
		t.Fatalf("drift of the nested module: %+v", ws.Drift(m, fakeGit(root)))
	}
	if m, err := ws.LoadModule(filepath.Join(root, "a", "no-go-mod-here")); m != nil || err != nil {
		t.Fatalf("a dir with no go.mod: %+v %v", m, err)
	}
	if m, err := ws.LoadModule(t.TempDir()); m != nil || err != nil {
		t.Fatalf("a dir outside the workspace: %+v %v", m, err)
	}

	var out, errb strings.Builder
	code := Run([]string{"drift", nested}, &out, &errb)
	// The fixture dirs are not git repositories, so the pin reports unknown
	// (exit 5); what matters is that the nested module is read, not refused.
	if code == weavecli.ExitInvalidArg || strings.Contains(errb.String(), "is not a module of") || !strings.Contains(out.String(), "example.com/a/optional -> b ") {
		t.Fatalf("mod drift on the nested module: code %d out %q err %q", code, out.String(), errb.String())
	}
}
