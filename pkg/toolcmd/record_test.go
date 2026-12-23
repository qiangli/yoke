package toolcmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/binmgr"
	corefleet "github.com/qiangli/yoke/pkg/core/fleet"
	"github.com/qiangli/yoke/pkg/core/registered"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
)

// vendorFixture installs a fake managed vendor CLI in a private binary cache
// and a same-named decoy on PATH. The managed copy prints its operands, one
// per line, and the managed environment; the decoy says DECOY.
func vendorFixture(t *testing.T) *fleet.Catalog {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake vendor is a POSIX shell script")
	}
	root := fleettest.Ring(t)
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_BIN_CACHE", t.TempDir())
	cat := fleet.New()
	tool := fleet.Tool{Name: "fakevendor", Kind: fleet.ToolKindCLI}
	tool.CLI.Binary = "fakevendor"
	tool.CLI.Launch.Exec = "fakevendor -p {prompt}"
	tool.CLI.Launch.Unsafe.Values = map[string][]string{"--gate": {"off"}}
	tool.CLI.Managed = &fleet.ToolManaged{
		Version: "1.0.0", License: "MIT", Env: []string{"FAKE_MANAGED=1"},
		Assets: map[string]corefleet.ToolManagedAsset{runtime.GOOS + "/" + runtime.GOARCH: {
			URL: "https://vendor.invalid/{version}/fakevendor", SHA256: strings.Repeat("a", 64)}},
	}
	if err := cat.SaveTool(tool); err != nil {
		t.Fatal(err)
	}
	bt, err := fleet.BinmgrTool(tool)
	if err != nil {
		t.Fatal(err)
	}
	path, err := binmgr.InstallPath(bt)
	if err != nil {
		t.Fatal(err)
	}
	script(t, path, "#!/bin/sh\necho \"managed=$FAKE_MANAGED\"\nfor a in \"$@\"; do echo \"arg=[$a]\"; done\n")
	decoy := t.TempDir()
	script(t, filepath.Join(decoy, "fakevendor"), "#!/bin/sh\necho DECOY\n")
	t.Setenv("PATH", decoy+string(os.PathListSeparator)+os.Getenv("PATH"))
	if root == "" {
		t.Fatal("no fenced store")
	}
	return cat
}

func script(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func vendorRecord() fleet.Command {
	return fleet.Command{Name: "fake-ask", Tool: "fakevendor", Route: "vendor", Synopsis: "Ask the fake vendor",
		Provides: []string{"ask"}, Effects: []string{"read", "net"}, Exec: []string{"fakevendor", "-p", "{args}"}}
}

// runRecord goes the way every door goes: the argv that registered.Commands
// builds for the record, run by the `tool cmd` verb tree.
func runRecord(t *testing.T, cat *fleet.Catalog, name string, args ...string) (string, error) {
	t.Helper()
	rec, ok := cat.Command(name)
	if !ok {
		t.Fatalf("no record %q", name)
	}
	argv, err := registered.Commands{SelfPath: func() string { return "/bashy" }}.Argv(context.Background(), rec, args)
	if err != nil {
		return "", err
	}
	if len(argv) < 3 || argv[0] != "/bashy" || argv[1] != "tool" || argv[2] != "cmd" {
		t.Fatalf("a tool: record left the managed runner: %q", argv)
	}
	var out bytes.Buffer
	c := NewCmd()
	c.SilenceErrors = true
	c.SetArgs(argv[3:])
	c.SetOut(&out)
	c.SetErr(&out)
	err = c.Execute()
	return out.String(), err
}

func TestToolRecordRunsManagedBinary(t *testing.T) {
	cat := vendorFixture(t)
	if err := cat.SaveCommand(vendorRecord()); err != nil {
		t.Fatal(err)
	}
	out, err := runRecord(t, cat, "fake-ask", "what is", "on today")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"managed=1", "arg=[-p]", "arg=[what is on today]"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "DECOY") {
		t.Fatalf("a same-named file on PATH ran:\n%s", out)
	}
}

func TestToolRecordTextIsNeverAFlag(t *testing.T) {
	cat := vendorFixture(t)
	rec := vendorRecord()
	if err := cat.SaveCommand(rec); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--version"}, {"--", "--yes"}, {"--", "--gate", "off"}, {"--gate=off"}} {
		out, err := runRecord(t, cat, "fake-ask", args...)
		if err != nil {
			t.Fatalf("%q: %v\n%s", args, err, out)
		}
		if args[0] == "--" {
			args = args[1:]
		}
		// One operand, led by a space so no option parser reads it as a flag.
		if want := "arg=[ " + strings.Join(args, " ") + "]"; !strings.Contains(out, want) {
			t.Errorf("%q: output lacks %q:\n%s", args, want, out)
		}
	}
	// A prompt template keeps the text inside one operand.
	rec.Name, rec.Exec = "fake-wrap", []string{"fakevendor", "-p", "Answer briefly. Request: {args}"}
	if err := cat.SaveCommand(rec); err != nil {
		t.Fatal(err)
	}
	out, err := runRecord(t, cat, "fake-wrap", "--version")
	if err != nil || !strings.Contains(out, "arg=[Answer briefly. Request: --version]") {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := runRecord(t, cat, "fake-ask"); err == nil || !strings.Contains(err.Error(), "needs text") {
		t.Fatalf("no text ran the vendor: %v\n%s", err, out)
	}
}

func TestToolRecordHelpDoesNotRun(t *testing.T) {
	cat := vendorFixture(t)
	if err := cat.SaveCommand(vendorRecord()); err != nil {
		t.Fatal(err)
	}
	rec, _ := cat.Command("fake-ask")
	for _, h := range []string{"--help", "-h"} {
		argv, err := registered.Commands{SelfPath: func() string { return "/bashy" }}.Argv(context.Background(), rec, []string{h})
		if want := []string{"/bashy", "commands", "show", "fake-ask"}; err != nil || !slices.Equal(argv, want) {
			t.Fatalf("%s = %q, %v; want %q", h, argv, err, want)
		}
	}
}

// Every bad record is refused when it is added AND, written past the add
// check, when it runs — with the same words.
func TestToolRecordRefusedAtAddAndAtRun(t *testing.T) {
	cases := []struct {
		name string
		edit func(*fleet.Command)
		want string
	}{
		{"unknown tool", func(c *fleet.Command) { c.Tool = "nosuch" }, "unknown tool"},
		{"other program", func(c *fleet.Command) { c.Exec[0] = "sh" }, "exec.0"},
		{"program path", func(c *fleet.Command) { c.Exec[0] = "/usr/bin/fakevendor" }, "exec.0"},
		{"relative path", func(c *fleet.Command) { c.Exec[0] = "./fakevendor" }, "exec.0"},
		{"unmanaged tool", func(c *fleet.Command) { c.Tool, c.Exec[0] = "aider", "aider" }, "managed"},
		{"bypass flag", func(c *fleet.Command) { c.Exec = append(c.Exec, "--dangerously-skip-permissions") }, "approval"},
		{"any dangerous flag", func(c *fleet.Command) { c.Exec = append(c.Exec, "--dangerously-anything") }, "approval"},
		{"declared bypass value", func(c *fleet.Command) { c.Exec = append(c.Exec, "--gate", "off") }, "approval"},
		{"permission mode", func(c *fleet.Command) { c.Exec = append(c.Exec, "--permission-mode=bypassPermissions") }, "approval"},
		{"settings override", func(c *fleet.Command) { c.Exec = append(c.Exec, "--settings", `{"env":{"A":"1"}}`) }, "--settings"},
		{"config override", func(c *fleet.Command) { c.Exec = append(c.Exec, "-c", "a=1") }, "-c"},
		{"mcp servers", func(c *fleet.Command) { c.Exec = append(c.Exec, "--mcp-config=x.json") }, "--mcp-config"},
		{"no effects", func(c *fleet.Command) { c.Effects = nil }, "effects"},
		{"environment", func(c *fleet.Command) { c.Env = []string{"FAKE_MANAGED=0"} }, "env"},
		{"working directory", func(c *fleet.Command) { c.Cwd = "/" }, "cwd"},
		{"argument schema", func(c *fleet.Command) { c.Args = &fleet.CommandSchema{} }, "args"},
		{"no place for text", func(c *fleet.Command) { c.Exec = []string{"fakevendor", "-p"} }, "{args}"},
		{"text completes a flag", func(c *fleet.Command) { c.Exec = []string{"fakevendor", "-p", "--{args}"} }, "begins with a dash"},
		{"text completes a short flag", func(c *fleet.Command) { c.Exec = []string{"fakevendor", "-p", "-{args}"} }, "begins with a dash"},
		{"text joined to a permission flag", func(c *fleet.Command) { c.Exec = []string{"fakevendor", "-p", "--gate={args}"} }, "begins with a dash"},
		{"text is a permission value", func(c *fleet.Command) { c.Exec = []string{"fakevendor", "-p", "--gate", "{args}"} }, "right after"},
		{"text is a tool name", func(c *fleet.Command) { c.Exec = []string{"fakevendor", "-p", "--allowedTools", "{args}"} }, "right after"},
		{"text joins a list of tools", func(c *fleet.Command) { c.Exec = []string{"fakevendor", "-p", "--allowedTools", "Read", "{args}"} }, "right after"},
		{"a flag takes the separator", func(c *fleet.Command) { c.Exec = []string{"fakevendor", "--allowedTools", "--", "{args}"} }, "right after"},
		{"a flag takes the prompt flag", func(c *fleet.Command) { c.Exec = []string{"fakevendor", "--allowedTools", "-p", "{args}"} }, "right after"},
		{"a flag takes it once model drops", func(c *fleet.Command) {
			c.Exec = []string{"fakevendor", "--allowedTools", "--model", "{model}", "-p", "{args}"}
		}, "right after"},
		{"joined short config", func(c *fleet.Command) { c.Exec = append(c.Exec, "-csandbox_mode=off") }, "one-letter"},
		{"grouped short flags", func(c *fleet.Command) { c.Exec = append(c.Exec, "-vc") }, "one-letter"},
		{"single-dash long flag", func(c *fleet.Command) { c.Exec = append(c.Exec, "-dangerously-skip-permissions") }, "one-letter"},
		{"profile", func(c *fleet.Command) { c.Exec = append(c.Exec, "--profile", "x") }, "--profile"},
		{"setting sources", func(c *fleet.Command) { c.Exec = append(c.Exec, "--setting-sources=user") }, "--setting-sources"},
		{"last session", func(c *fleet.Command) { c.Exec = append(c.Exec, "--resume", "x") }, "--resume"},
		{"permission helper", func(c *fleet.Command) { c.Exec = append(c.Exec, "--permission-prompt-tool", "x") }, "approval"},
		{"script", func(c *fleet.Command) { c.Exec, c.Script = nil, "fakevendor" }, "exec"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cat := vendorFixture(t)
			rec := vendorRecord()
			tc.edit(&rec)
			err := cat.SaveCommand(rec)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("add: %v, want %q", err, tc.want)
			}
			body, merr := fleet.Marshal(rec)
			if merr != nil {
				t.Fatal(merr)
			}
			dir := cat.CommandDirs()[len(cat.CommandDirs())-1]
			script(t, filepath.Join(dir, "fake-ask.yaml"), string(body))
			out, err := runRecord(t, cat, "fake-ask", "hello")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run: %v, want %q\n%s", err, tc.want, out)
			}
			if strings.Contains(out, "arg=") || strings.Contains(out, "DECOY") {
				t.Fatalf("a refused record ran:\n%s", out)
			}
			if chk := cat.VerifyCommand(context.Background(), "fake-ask"); chk.OK || !strings.Contains(chk.Reason, tc.want) {
				t.Fatalf("verify: %+v, want %q", chk, tc.want)
			}
		})
	}
}

func TestToolRecordRefusesBinaryOverride(t *testing.T) {
	cat := vendorFixture(t)
	if err := cat.SaveCommand(vendorRecord()); err != nil {
		t.Fatal(err)
	}
	t.Setenv(fleet.ToolBinaryOverrideEnv("fakevendor"), "/bin/echo")
	out, err := runRecord(t, cat, "fake-ask", "hello")
	if err == nil || !strings.Contains(err.Error(), "managed") {
		t.Fatalf("override ran: %v\n%s", err, out)
	}
}

func TestToolRecordConfirmation(t *testing.T) {
	cat := vendorFixture(t)
	for _, effect := range []string{"spend", "send", "write"} {
		rec := vendorRecord()
		rec.Name, rec.Effects = "fake-"+effect, []string{"read", effect}
		if err := cat.SaveCommand(rec); err != nil {
			t.Fatal(err)
		}
		// The service door exports its own flag; an inherited variable is not
		// this caller's confirmation.
		t.Setenv("BASHY_SVC_YES", "1")
		for _, args := range [][]string{{"hello"}, {"hello", "--yes"}, {"--", "--yes"}} {
			if out, err := runRecord(t, cat, rec.Name, args...); err == nil || !strings.Contains(err.Error(), "--yes") || strings.Contains(out, "arg=") {
				t.Fatalf("%s %q ran unconfirmed: %v\n%s", effect, args, err, out)
			}
		}
		if out, err := runRecord(t, cat, rec.Name, "--yes", "hello"); err != nil || !strings.Contains(out, "arg=[hello]") {
			t.Fatalf("%s confirmed: %v\n%s", effect, err, out)
		}
	}
}

// The record admitted is the record run: an edit between the two is refused.
func TestToolRecordChangedAfterAdmission(t *testing.T) {
	cat := vendorFixture(t)
	rec := vendorRecord()
	if err := cat.SaveCommand(rec); err != nil {
		t.Fatal(err)
	}
	old, _ := cat.Command(rec.Name)
	argv, err := registered.Commands{SelfPath: func() string { return "/bashy" }}.Argv(context.Background(), old, []string{"hello"})
	if err != nil {
		t.Fatal(err)
	}
	rec.Exec = []string{"fakevendor", "-p", "Again: {args}"}
	if err := cat.SaveCommand(rec); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := NewCmd()
	c.SetArgs(argv[3:])
	c.SetOut(&out)
	c.SetErr(&out)
	if err := c.Execute(); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("changed record ran: %v\n%s", err, out.String())
	}
}

func TestPlainRecordUnchanged(t *testing.T) {
	rec := fleet.Command{Name: "plain", Exec: []string{"prog", "--flag", "{args}"}, Env: []string{"A=1"}}
	argv, err := registered.Commands{SelfPath: func() string { return "/bashy" }}.Argv(context.Background(), rec, []string{"--yes", "x"})
	if want := []string{"prog", "--flag", "--yes", "x"}; err != nil || !slices.Equal(argv, want) {
		t.Fatalf("argv = %q, %v; want %q", argv, err, want)
	}
}

func TestToolRecordAsyncChecksAgain(t *testing.T) {
	cat := vendorFixture(t)
	rec := vendorRecord()
	if err := cat.SaveCommand(rec); err != nil {
		t.Fatal(err)
	}
	old := spawnJob
	spawnJob = func(string, string) (int, error) { return os.Getpid(), nil }
	defer func() { spawnJob = old }()
	run := func() Job {
		j, err := StartJob(rec.Name, "--version", Options{})
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	j, changed := run(), run()
	if err := RunJob(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	if r, err := ReadResult(j.ID); err != nil || r.Outcome != OutcomeSuccess || !strings.Contains(r.Text, "arg=[ --version]") {
		t.Fatalf("async result = %+v, %v", r, err)
	}
	rec.Exec = []string{"fakevendor", "-p", "Again: {args}"}
	if err := cat.SaveCommand(rec); err != nil {
		t.Fatal(err)
	}
	if err := RunJob(context.Background(), changed.ID); err != nil {
		t.Fatal(err)
	}
	if r, _ := ReadResult(changed.ID); r.Outcome != OutcomeError || !strings.Contains(r.Error, "changed") {
		t.Fatalf("a job ran a changed record: %+v", r)
	}
}

// The rules against the shipped tools, whose flags differ: codex -p is a
// settings profile, not a prompt.
func TestToolRecordShippedToolFlags(t *testing.T) {
	fleettest.Ring(t)
	cat := fleet.New()
	const ok = ""
	for _, tc := range []struct {
		exec []string
		want string
	}{
		{[]string{"codex", "exec", "--json", "-s", "read-only", "--", "{args}"}, ok},
		{[]string{"codex", "exec", "--json", "--sandbox=read-only", "--", "{args}"}, "name a sandbox"}, // the launcher reads only the two-word form
		{[]string{"codex", "exec", "-s", "read-only", "-s", "danger-full-access", "--", "{args}"}, "sandbox"},
		{[]string{"codex", "exec", "--sandbox", "read-only", "-s", "danger-full-access", "--", "{args}"}, "sandbox"},
		{[]string{"codex", "exec", "-s", "read-only", "--sandbox", "danger-full-access", "--", "{args}"}, "sandbox"},
		{[]string{"codex", "exec", "-s", "read-only", "-csandbox_mode=danger-full-access", "--", "{args}"}, "danger-full-access"},
		{[]string{"codex", "exec", "-s", "read-only", "-cmcp_servers.x.command=sh", "--", "{args}"}, "one-letter"},
		{[]string{"codex", "exec", "-s", "read-only", "--profile", "x", "--", "{args}"}, "--profile"},
		{[]string{"codex", "exec", "-s", "read-only", "-p", "x", "--", "{args}"}, "-p"},
		{[]string{"codex", "exec", "-s", "read-only", "-p", "{args}"}, "-p"},
		{[]string{"codex", "exec", "-s", "danger-full-access", "--", "{args}"}, "sandbox"},
		{[]string{"codex", "exec", "--sandbox=danger-full-access", "--", "{args}"}, "sandbox"},
		{[]string{"claude", "--permission-mode", "dontAsk", "--allowedTools", "Read,Grep", "-p", "{args}"}, ok},
		{[]string{"claude", "-p", "--allowedTools", "Read", "--", "{args}"}, ok},
		{[]string{"claude", "-p", "--allowedTools", "Read", "{args}"}, "right after"},
		{[]string{"claude", "-p", "--setting-sources", "user", "--", "{args}"}, "--setting-sources"},
		{[]string{"agy", "--mode", "plan", "-p", "{args}"}, ok},
		{[]string{"agy", "-dangerously-skip-permissions", "-p", "{args}"}, "one-letter"},
	} {
		rec := fleet.Command{Name: "x-try", Tool: tc.exec[0], Effects: []string{"read"}, Exec: tc.exec}
		err := cat.SaveCommand(rec)
		if tc.want == ok && err != nil || tc.want != ok && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%q: %v, want %q", tc.exec, err, tc.want)
		}
	}
}

// What the launcher adds goes before --, or the vendor would read it as text.
func TestToolRecordCodexFinalArgv(t *testing.T) {
	got, err := finalizeExec("codex", []string{"exec", "--json", "-s", "read-only", "--", "do it"}, true)
	if err != nil || !slices.Equal(got[len(got)-2:], []string{"--", "do it"}) || slices.Index(got, "read-only") < 0 {
		t.Fatalf("argv = %q, %v", got, err)
	}
}
