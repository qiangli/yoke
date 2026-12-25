package flagwish

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/qiangli/coreutils/tool"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func demoTool() *tool.Tool {
	t := &tool.Tool{Name: "demo", Synopsis: "a demo", Usage: "Usage: demo [flags]"}
	t.Run = func(rc *tool.RunContext, args []string) int {
		fs := pflag.NewFlagSet("demo", pflag.ContinueOnError)
		fs.Int("profile", 1, "which profile")
		fs.Bool("dry-run", false, "preview")
		fs.String("browser", "", "which browser")
		ops, code := Parse(rc, t, fs, args)
		if code >= 0 {
			return code
		}
		p, _ := fs.GetInt("profile")
		_, _ = rc.Out.Write([]byte("ran profile=" + string(rune('0'+p)) + " " + strings.Join(ops, ",") + "\n"))
		return 0
	}
	return t
}

func run(t *testing.T, args ...string) (out, errOut string, code int) {
	t.Helper()
	var o, e bytes.Buffer
	rc := &tool.RunContext{Stdio: tool.Stdio{In: strings.NewReader(""), Out: &o, Err: &e}}
	code = demoTool().Run(rc, args)
	return o.String(), e.String(), code
}

// A mistyped flag never runs the command: exit 2, the nearest flag, the
// corrected command in full, and the wish on record. (A unique
// abbreviation such as --profil is not a mistake: tool.Parse accepts it.)
func TestUnknownFlagIsRefusedWithTheFix(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	out, errOut, code := run(t, "--porfile", "2", "tabs", "my page")
	if code != 2 || out != "" {
		t.Fatalf("exit %d, stdout %q: a mistyped flag must run nothing", code, out)
	}
	for _, want := range []string{
		"demo: unknown flag: --porfile",
		"nearest flag is --profile; run: bashy demo --profile 2 tabs 'my page'",
		"nothing ran. The wish for --porfile is recorded in ",
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("error lacks %q:\n%s", want, errOut)
		}
	}
	if strings.Contains(errOut, "GNU") {
		t.Errorf("a yoke tool's error talks about GNU flags:\n%s", errOut)
	}
	// The value form keeps its value.
	_, errOut, _ = run(t, "--dryrun=true", "x")
	if !strings.Contains(errOut, "run: bashy demo --dry-run=true x") {
		t.Errorf("--flag=value was not corrected in place:\n%s", errOut)
	}
}

// A flag with no near neighbour names --help, and repeats are counted.
func TestWishIsCountedAndValuesAreNeverRecorded(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	var captured [][2]string
	prev := Capture
	Capture = func(_ io.Writer, tool, flag string) {
		captured = append(captured, [2]string{tool, flag})
	}
	t.Cleanup(func() { Capture = prev })
	_, errOut, code := run(t, "--note", "s3cret-text", "--browser=edge", "operand-secret")
	if code != 2 || !strings.Contains(errOut, "no flag of this command is close to --note; list them with: bashy demo --help") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	_, errOut, _ = run(t, "--note", "again")
	if !strings.Contains(errOut, "--note was asked of this command 2 times on this host") {
		t.Errorf("second sighting not counted:\n%s", errOut)
	}
	b, err := os.ReadFile(File())
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); strings.Contains(s, "s3cret") || strings.Contains(s, "operand-secret") || strings.Contains(s, "edge") || strings.Contains(s, "again") {
		t.Fatalf("the wish log holds a value or operand:\n%s", s)
	}
	c := Counts()
	if len(c) != 1 || c[0].Tool != "bashy demo" || c[0].Flag != "--note" || c[0].Count != 2 {
		t.Fatalf("counts = %+v", c)
	}
	if want := [][2]string{{"bashy demo", "--note"}, {"bashy demo", "--note"}}; !reflect.DeepEqual(captured, want) {
		t.Fatalf("captured = %+v, want %+v", captured, want)
	}
}

func TestFlagwishStaysStandalone(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps .: %v\n%s", err, out)
	}
	for _, dep := range strings.Fields(string(out)) {
		if dep == "github.com/qiangli/yoke/pkg/feedback" ||
			dep == "github.com/qiangli/yoke/pkg/todo" ||
			dep == "github.com/qiangli/yoke/pkg/bus" ||
			strings.HasPrefix(dep, "github.com/qiangli/yoke/external/") {
			t.Errorf("pkg/flagwish links %s", dep)
		}
	}
}

// Everything that is not an unknown flag is tool.Parse unchanged.
func TestOtherOutcomesAreUnchanged(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	if out, errOut, code := run(t, "--profile", "2", "a"); code != 0 || out != "ran profile=2 a\n" || errOut != "" {
		t.Fatalf("a valid call: exit %d out %q err %q", code, out, errOut)
	}
	_, errOut, code := run(t, "--profile")
	if code != 2 || !strings.Contains(errOut, "flag needs an argument") || strings.Contains(errOut, "nearest flag") {
		t.Fatalf("a missing value is not a spelling problem: exit %d\n%s", code, errOut)
	}
	if out, _, code := run(t, "--help"); code != 0 || !strings.Contains(out, "Usage: demo") {
		t.Fatalf("--help: exit %d %q", code, out)
	}
	if _, err := os.Stat(File()); err == nil {
		t.Fatal("a wish was recorded with no unknown flag")
	}
	if _, errOut, code := run(t, "-z"); code != 2 || !strings.Contains(errOut, "no flag of this command is close to -z") {
		t.Fatalf("unknown shorthand: exit %d\n%s", code, errOut)
	}
}

// One flag written in another style or spelling is named exactly.
func TestStyleAndSpellingVariants(t *testing.T) {
	fs := pflag.NewFlagSet("x", pflag.ContinueOnError)
	for _, n := range []string{"dry-run", "color", "normalize", "no-input", "max-bytes", "profile"} {
		fs.Bool(n, false, "")
	}
	for wrote, want := range map[string]string{
		"dryrun": "dry-run", "dry_run": "dry-run", "dryRun": "dry-run", "DRY-RUN": "dry-run",
		"colour": "color", "normalise": "normalize", "noinput": "no-input", "max_bytes": "max-bytes",
	} {
		if got, ok := Nearest(fs, wrote); !ok || got != want {
			t.Errorf("Nearest(%q) = %q, %v; want %q", wrote, got, ok, want)
		}
	}
	if got, ok := Nearest(fs, "verbose"); ok {
		t.Errorf("an unrelated flag was matched to %q", got)
	}
}

// A stand-in for a real program keeps its message, suggests no other flag,
// counts the wish and names the command that asks for the flag.
func TestUpstreamFlagIsCountedAndLeadsToShaping(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	tr := &tool.Tool{Name: "tar", Usage: "Usage: tar"}
	fs := pflag.NewFlagSet("tar", pflag.ContinueOnError)
	fs.SetOutput(&bytes.Buffer{})
	fs.String("exclude", "", "")
	var o, e bytes.Buffer
	rc := &tool.RunContext{Stdio: tool.Stdio{In: strings.NewReader(""), Out: &o, Err: &e}}
	_, code := ParseUpstream(rc, tr, fs, []string{"--exclude-vcs", "-cf", "a.tar", "."})
	got := e.String()
	if code != 2 || strings.Contains(got, "nearest flag") {
		t.Fatalf("exit %d; a real program's flag must not be 'corrected' to another:\n%s", code, got)
	}
	for _, want := range []string{
		"tar: unknown flag: --exclude-vcs",
		"--exclude-vcs is recorded as a missing flag (asked 1 time(s) on this host)",
		"have it added: bashy shape wish bashy 'tar: accept --exclude-vcs as the real tar does'",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("error lacks %q:\n%s", want, got)
		}
	}
}

func cobraTree(ran *bool) *cobra.Command {
	root := &cobra.Command{Use: "todo", SilenceErrors: true, SilenceUsage: true}
	done := &cobra.Command{Use: "done ID", RunE: func(*cobra.Command, []string) error { *ran = true; return nil }}
	done.Flags().String("workaround", "", "")
	root.AddCommand(done)
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	return root
}

// A cobra verb refuses the same way, and a verb with its own flag-error
// function keeps it.
func TestCobraVerb(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	ran := false
	root := cobraTree(&ran)
	argv := []string{"done", "abc123", "--workarround", "use x"}
	Cobra(root, argv)
	root.SetArgs(argv)
	err := root.Execute()
	if err == nil || ran {
		t.Fatalf("a mistyped flag ran the verb (err %v)", err)
	}
	for _, want := range []string{
		"unknown flag: --workarround",
		"bashy todo: nearest flag is --workaround; run: bashy todo done abc123 --workaround 'use x'",
		"bashy todo: nothing ran. The wish for --workarround is recorded in ",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q:\n%v", want, err)
		}
	}
	own := errors.New("my own words")
	root = cobraTree(&ran)
	root.SetFlagErrorFunc(func(*cobra.Command, error) error { return own })
	Cobra(root, []string{"done", "--nope"})
	root.SetArgs([]string{"done", "--nope"})
	if err := root.Execute(); !errors.Is(err, own) {
		t.Fatalf("a verb's own flag error was replaced: %v", err)
	}
}

// A test that sets no BASHY_HOME records nothing: made-up flags in a test
// run must not reach the host's wish log.
func TestGoTestsDoNotWriteTheHostLog(t *testing.T) {
	t.Setenv("BASHY_HOME", "")
	if f := File(); f != "" {
		t.Fatalf("File() in a test with no BASHY_HOME = %q, want none", f)
	}
	if n := Record("demo", "--x", "", nil); n != 0 {
		t.Fatalf("Record wrote in a test with no BASHY_HOME (count %d)", n)
	}
	_, errOut, code := run(t, "--porfile", "2")
	if code != 2 || !strings.Contains(errOut, "nearest flag is --profile") || strings.Contains(errOut, "recorded") {
		t.Fatalf("exit %d; the fix must still be named, with no claim of a record:\n%s", code, errOut)
	}
}

// A flag a stand-in names and refuses is a wish too; a refusal that is not
// about a flag is reported as before.
func TestNotSupportedFlagIsCountedAndLeadsToShaping(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	tr := &tool.Tool{Name: "tar"}
	call := func(what string) string {
		var e bytes.Buffer
		rc := &tool.RunContext{Stdio: tool.Stdio{Err: &e}}
		if code := NotSupported(rc, tr, what); code != 2 {
			t.Fatalf("NotSupported(%q) = %d, want 2", what, code)
		}
		return e.String()
	}
	got := call("--exclude-vcs")
	for _, want := range []string{
		"tar: --exclude-vcs is not supported by pure-Go coreutils",
		"--exclude-vcs is recorded as a missing flag (asked 1 time(s) on this host)",
		"have it added: bashy shape wish bashy 'tar: accept --exclude-vcs as the real tar does'",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("error lacks %q:\n%s", want, got)
		}
	}
	if got := call("-t/--type"); !strings.Contains(got, "accept -t as the real tar does") {
		t.Errorf("a flag written with its long form was not picked out:\n%s", got)
	}
	if got := call("text list output (use --json)"); strings.Contains(got, "recorded") || strings.Contains(got, "shape wish") {
		t.Errorf("a refusal that names no flag was treated as a wish:\n%s", got)
	}
	if c := Counts(); len(c) != 2 {
		t.Fatalf("counts = %+v, want the two flags", c)
	}
}
