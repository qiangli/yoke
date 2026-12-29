package agentlaunch

import (
	"reflect"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

// A tool whose approval gate is an environment variable, or whose one-shot
// launch never asks, follows the same rules as one with a flag.
func TestFinalizeEnv(t *testing.T) {
	t.Setenv(UnsafeLaunchEnv, "")
	open := func() bool { return false }
	box := func() bool { return true }
	spec := fleet.ToolUnsafe{Env: map[string]fleet.ToolUnsafeEnv{"MODE": {ReadOnly: "read-only", Ask: "ask"}}}
	for _, c := range []struct {
		name string
		opt  Options
		want string // "" is a refusal
	}{
		{"unattended", Options{Containerized: open}, ""},
		{"accepted", Options{Containerized: open, AllowUnsafe: true}, "full"},
		{"container", Options{Containerized: box}, "full"},
		{"read-only", Options{Containerized: box, ReadOnly: true, AllowUnsafe: true}, "read-only"},
		{"no-yolo", Options{Containerized: box, DenyUnsafe: true}, "ask"},
		{"attended", Options{Containerized: open, Attended: true}, "ask"},
		{"dry run", Options{Containerized: open, DryRun: true}, "full"},
	} {
		c.opt.Unsafe = spec
		in := []string{"A=1", "MODE=full"}
		got, err := finalizeEnv("custom", in, c.opt)
		if c.want == "" {
			if err == nil || !strings.Contains(err.Error(), "MODE=full") {
				t.Errorf("%s: env %v, err %v, want a refusal that names MODE=full", c.name, got, err)
			}
			continue
		}
		if want := []string{"A=1", "MODE=" + c.want}; err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: env %v, err %v, want %v", c.name, got, err, want)
		}
		if in[1] != "MODE=full" {
			t.Errorf("%s: the caller's env was changed", c.name)
		}
	}

	// A tool that acts without asking and has a setting to stop it: the
	// setting is added for read-only, and an undeclared Ask changes nothing.
	add := fleet.ToolUnsafe{Env: map[string]fleet.ToolUnsafeEnv{"LOCK": {ReadOnly: "deny"}}}
	for in, want := range map[string]string{"run": "run --no-write", "--model m -p": "--model m --no-write -p"} {
		args, err := FinalizeArgs("custom", strings.Fields(in), Options{ReadOnly: true, Unsafe: fleet.ToolUnsafe{ReadOnlyArgs: []string{"--no-write"}}})
		if got := strings.Join(args, " "); err != nil || got != want {
			t.Errorf("read-only args: %q, %v, want %q", got, err, want)
		}
	}
	for _, c := range []struct {
		opt  Options
		want []string
	}{
		{Options{ReadOnly: true, Unsafe: add}, []string{"A=1", "LOCK=deny"}},
		{Options{DenyUnsafe: true, Unsafe: add}, []string{"A=1"}},
		{Options{Containerized: open, Unsafe: add}, []string{"A=1"}},
	} {
		if got, err := finalizeEnv("custom", []string{"A=1"}, c.opt); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("added setting: env %v, err %v, want %v", got, err, c.want)
		}
	}

	for _, c := range []struct {
		name string
		opt  Options
		ok   bool
	}{
		{"unattended", Options{Containerized: open}, false},
		{"accepted", Options{Containerized: open, AllowUnsafe: true}, true},
		{"container", Options{Containerized: box}, true},
		{"read-only", Options{Containerized: box, ReadOnly: true}, false},
		{"no-yolo", Options{Containerized: box, DenyUnsafe: true}, false},
		{"read-only over ACP", Options{Containerized: open, ReadOnly: true, ACP: true}, true},
		{"read-only terminal", Options{Containerized: open, ReadOnly: true, Steer: true}, true},
	} {
		c.opt.Unsafe = fleet.ToolUnsafe{OneShot: true}
		if _, err := finalizeEnv("custom", nil, c.opt); (err == nil) != c.ok {
			t.Errorf("one shot, %s: err %v, want ok=%v", c.name, err, c.ok)
		}
	}
}
