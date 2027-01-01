package contain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// helperArg as os.Args[1] turns the test binary into the helper process the
// contained runs exec, so the tests need no host tool (cat, sh, true) and run
// the same on every OS. It rides in argv, not the environment, because the
// environment is exactly what containment scrubs.
const helperArg = "-contain.helper"

// helperExe is the absolute path of this test binary.
var helperExe string

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == helperArg {
		os.Exit(helperMain(os.Args[2:]))
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "contain test: executable:", err)
		os.Exit(2)
	}
	helperExe = exe
	os.Exit(m.Run())
}

// helperMain is the helper process: "cat FILE" copies FILE to stdout, "env"
// prints the environment one variable per line, "args A..." prints each
// argument on its own line, and no mode exits 0.
func helperMain(args []string) int {
	if len(args) == 0 {
		return 0
	}
	switch args[0] {
	case "cat":
		if len(args) != 2 {
			return 2
		}
		f, err := os.Open(args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer f.Close()
		if _, err := io.Copy(os.Stdout, f); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	case "env":
		for _, kv := range os.Environ() {
			fmt.Println(kv)
		}
	case "args":
		for _, a := range args[1:] {
			fmt.Println(a)
		}
	case "sleep":
		time.Sleep(10 * time.Second)
	default:
		fmt.Fprintln(os.Stderr, "unknown helper mode", args[0])
		return 2
	}
	return 0
}

// run executes the helper in mode under contain.Run, declaring a read
// effect (the helper has no atlas row), and returns its combined output.
func run(t *testing.T, level Level, dir, cap string, argv0 string, mode ...string) (Result, string, error) {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	r, runErr := Run(context.Background(), Spec{
		Dir: dir, Argv: append([]string{argv0, helperArg}, mode...), Level: level, Cap: cap,
		Effects: []string{"read"}, Stdout: out, Stderr: out,
	})
	b, _ := os.ReadFile(out.Name())
	return r, string(b), runErr
}

func runCat(t *testing.T, level Level, dir, file, cap string) (Result, string, error) {
	t.Helper()
	return run(t, level, dir, cap, helperExe, "cat", file)
}

func TestDenialTable(t *testing.T) {
	t.Setenv("SHAPE_TEST_SECRET", "hunter2")
	clone := t.TempDir()
	outside := t.TempDir()
	secretFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("outside-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(clone, "in.txt")
	if err := os.WriteFile(inside, []byte("inside-ok"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("env scrubbed", func(t *testing.T) {
		env := strings.Join(Scrub(clone, nil, nil), "\n")
		if strings.Contains(env, "hunter2") || strings.Contains(env, "SHAPE_TEST_SECRET") {
			t.Fatalf("secret leaked into env: %s", env)
		}
		if !strings.Contains(strings.Join(Scrub(clone, []string{"SHAPE_TEST_SECRET"}, nil), "\n"), "SHAPE_TEST_SECRET=hunter2") {
			t.Fatal("explicit allowlist must pass the variable")
		}
	})

	t.Run("effect cap refusal", func(t *testing.T) {
		_, _, err := runCat(t, LevelProcess, clone, inside, "net")
		var ee *EffectError
		if !errors.As(err, &ee) {
			t.Fatalf("want EffectError, got %v", err)
		}
	})

	t.Run("declared effects stand in for the atlas lookup", func(t *testing.T) {
		// A host-installed interpreter has no atlas row, and an absent
		// declaration denies as unknown. Declaring effects says what is
		// about to run; it does not exempt it from the cap.
		out, err := os.CreateTemp(t.TempDir(), "out")
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		run := func(cap string, effects []string) (Result, error) {
			return Run(context.Background(), Spec{
				Dir: clone, Argv: []string{helperExe, helperArg, "cat", inside}, Level: LevelProcess,
				Cap: cap, Effects: effects, Stdout: out, Stderr: out,
			})
		}
		if _, err := run("read", []string{"net"}); err == nil {
			t.Fatal("declared effects outside the cap were allowed")
		}
		r, err := run("read,net", []string{"net"})
		if err != nil || r.ExitCode != 0 {
			t.Fatalf("r=%+v err=%v", r, err)
		}
	})

	t.Run("unsupported level is typed refusal", func(t *testing.T) {
		_, _, err := runCat(t, Level("vm"), clone, inside, "read")
		var ue *UnavailableError
		if !errors.As(err, &ue) || !errors.Is(err, ErrUnavailable) {
			t.Fatalf("want UnavailableError, got %v", err)
		}
	})

	t.Run("default level is bashy guards, no sandbox needed", func(t *testing.T) {
		// No bwrap, no sandbox-exec, no podman on PATH — only the helper,
		// found by name: the default run must not care, on any OS. A copy,
		// not a symlink, which Windows does not grant unprivileged users.
		bin := t.TempDir()
		name := "contain-helper"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		b, err := os.ReadFile(helperExe)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, name), b, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		r, out, err := run(t, "", clone, "read", "contain-helper", "cat", inside)
		if err != nil || r.ExitCode != 0 || r.Level != LevelProcess || out != "inside-ok" {
			t.Fatalf("r=%+v out=%q err=%v", r, out, err)
		}
	})

	t.Run("process level runs with scrubbed env", func(t *testing.T) {
		r, out, err := runCat(t, LevelProcess, clone, inside, "read")
		if err != nil || r.ExitCode != 0 || out != "inside-ok" {
			t.Fatalf("r=%+v out=%q err=%v", r, out, err)
		}
		r, out, err = run(t, LevelProcess, clone, "read", helperExe, "env")
		if err != nil || r.ExitCode != 0 {
			t.Fatalf("r=%+v out=%q err=%v", r, out, err)
		}
		if strings.Contains(out, "hunter2") || strings.Contains(out, "SHAPE_TEST_SECRET") {
			t.Fatalf("secret leaked into the child: %s", out)
		}
		real, err := filepath.EvalSymlinks(clone)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "HOME="+real+"\n") {
			t.Fatalf("child HOME is not the clone %s: %s", real, out)
		}
	})
}

// fakeOCI stands in for bashy oci: it records the request and runs the
// helper, which prints the argv it was asked to launch.
type fakeOCI struct {
	calls int
	dir   string
	argv  []string
	env   []string
}

func (f *fakeOCI) Argv(dir string, argv, env []string, _ Spec) ([]string, error) {
	f.calls++
	f.dir, f.argv, f.env = dir, argv, env
	return append([]string{helperExe, helperArg, "args"}, argv...), nil
}

func TestSandboxRoutesToOCI(t *testing.T) {
	t.Setenv("SHAPE_TEST_SECRET", "hunter2")
	clone := t.TempDir()
	out, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	oci := &fakeOCI{}
	r, err := Run(context.Background(), Spec{
		Dir: clone, Argv: []string{"/opt/host/bashy", "-c", "echo hi"}, Level: LevelSandbox,
		Cap: "read", Effects: []string{"read"}, OCI: oci, EnvSet: map[string]string{"X": "1"},
		Stdout: out, Stderr: out,
	})
	if err != nil || r.ExitCode != 0 || r.Level != LevelSandbox {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	if oci.calls != 1 || strings.Join(oci.argv, " ") != "bashy -c echo hi" {
		t.Fatalf("oci calls=%d argv=%q", oci.calls, oci.argv)
	}
	env := strings.Join(oci.env, "\n")
	if strings.Contains(env, "hunter2") || !strings.Contains(env, "X=1") {
		t.Fatalf("container env not the scrubbed candidate env: %s", env)
	}
	b, _ := os.ReadFile(out.Name())
	if string(b) != "bashy\n-c\necho hi\n" {
		t.Fatalf("launcher output = %q", b)
	}

	t.Run("effect cap refuses before the container starts", func(t *testing.T) {
		oci := &fakeOCI{}
		_, err := Run(context.Background(), Spec{
			Dir: clone, Argv: []string{"bashy"}, Level: LevelSandbox,
			Cap: "read", Effects: []string{"net"}, OCI: oci,
		})
		var ee *EffectError
		if !errors.As(err, &ee) || oci.calls != 0 {
			t.Fatalf("err=%v calls=%d", err, oci.calls)
		}
	})

	t.Run("process level never reaches oci", func(t *testing.T) {
		oci := &fakeOCI{}
		if _, err := Run(context.Background(), Spec{
			Dir: clone, Argv: []string{helperExe, helperArg}, Level: LevelProcess,
			Cap: "read", Effects: []string{"read"}, OCI: oci,
		}); err != nil || oci.calls != 0 {
			t.Fatalf("err=%v calls=%d", err, oci.calls)
		}
	})
}

func TestBashyOCIArgv(t *testing.T) {
	dir := filepath.Join(string(filepath.Separator)+"clone", "c1")
	spec := Spec{Dir: dir, MaxRSSBytes: 1 << 20, MaxProcs: 8}
	env := []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "BASHY_APP_DATA=" + filepath.Join(dir, "data"), "X=1"}

	t.Run("explicit image wins", func(t *testing.T) {
		t.Setenv(SandboxImageEnv, "example.invalid/bashy:test")
		got, err := (BashyOCI{}).Argv(dir, []string{"bashy", "-c", "true"}, env, spec)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"bashy", "oci", "run", "--rm", "-i", "--network=none",
			"-v", dir + ":/work", "-w", "/work", "--memory", "1048576", "--pids-limit", "8",
			"-e", "HOME=/work", "-e", "BASHY_APP_DATA=/work/data", "-e", "X=1",
			"--entrypoint", "bashy", "example.invalid/bashy:test", "-c", "true"}
		if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Fatalf("argv =\n%q\nwant\n%q", got, want)
		}
	})

	t.Run("shell overrides the bashy image entrypoint", func(t *testing.T) {
		// Bashy's scratch image declares ENTRYPOINT ["/bashy"].
		image := DefaultSandboxImagePrefix + "deadbeef"
		run := "printf '%s\\n' gate"
		got, err := (BashyOCI{Image: image}).Argv(dir, []string{"sh", "-c", run}, nil, Spec{})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"bashy", "oci", "run", "--rm", "-i", "--network=none",
			"-v", dir + ":/work", "-w", "/work", "--entrypoint", "sh", image, "-c", run}
		if !slices.Equal(got, want) {
			t.Fatalf("argv =\n%q\nwant\n%q", got, want)
		}
	})

	t.Run("no env means the running release's own image, not a refusal", func(t *testing.T) {
		t.Setenv(SandboxImageEnv, "")
		pinSandboxCommit(t, "deadbeefcafef00d")
		got, err := (BashyOCI{}).Argv(dir, []string{"bashy", "-c", "true"}, env, spec)
		if err != nil {
			t.Fatal(err)
		}
		want := "ghcr.io/qiangli/bashy-scratch:deadbeef"
		if !containsArg(got, want) {
			t.Fatalf("argv lacks the default image %q: %q", want, got)
		}
		if got := DefaultSandboxImage(); got != want {
			t.Fatalf("DefaultSandboxImage() = %q, want %q", got, want)
		}
	})

	t.Run("no commit anywhere is the last refusal", func(t *testing.T) {
		t.Setenv(SandboxImageEnv, "")
		pinSandboxCommit(t, "")
		if _, err := (BashyOCI{Image: "  "}).Argv(dir, []string{"bashy"}, env, spec); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("commitless build: want ErrUnavailable, got %v", err)
		}
	})
}

// pinSandboxCommit pins the release commit behind DefaultSandboxImage for
// one test. Production always reads the running binary's build info.
func pinSandboxCommit(t *testing.T, commit string) {
	t.Helper()
	old := sandboxReleaseCommit
	sandboxReleaseCommit = func() string { return commit }
	t.Cleanup(func() { sandboxReleaseCommit = old })
}

func containsArg(argv []string, want string) bool {
	for _, a := range argv {
		if a == want {
			return true
		}
	}
	return false
}

// defaultResolvingOCI proves the zero-setup path with a fake runner: it
// resolves the image through the real BashyOCI (no env, no override —
// Dragon has no podman, so the engine itself is never touched) and then
// runs the helper exactly like fakeOCI.
type defaultResolvingOCI struct {
	image string
}

func (f *defaultResolvingOCI) Argv(dir string, argv, env []string, s Spec) ([]string, error) {
	resolved, err := (BashyOCI{}).Argv(dir, argv, env, s)
	if err != nil {
		return nil, err
	}
	want := DefaultSandboxImage()
	if want == "" || !containsArg(resolved, want) {
		return nil, fmt.Errorf("test: resolved argv lacks the default image %q: %q", want, resolved)
	}
	f.image = want
	return append([]string{helperExe, helperArg, "args"}, argv...), nil
}

func TestSandboxZeroSetupDefaultImage(t *testing.T) {
	t.Setenv(SandboxImageEnv, "")
	pinSandboxCommit(t, "deadbeefcafef00d")
	want := "ghcr.io/qiangli/bashy-scratch:deadbeef"
	clone := t.TempDir()
	out, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	oci := &defaultResolvingOCI{}
	r, err := Run(context.Background(), Spec{
		Dir: clone, Argv: []string{"bashy", "-c", "true"}, Level: LevelSandbox,
		Cap: "read", Effects: []string{"read"}, OCI: oci,
		Stdout: out, Stderr: out,
	})
	if err != nil || r.ExitCode != 0 || r.Level != LevelSandbox {
		t.Fatalf("r=%+v err=%v", r, err)
	}
	if oci.image != want {
		t.Fatalf("image = %q, want default %q", oci.image, want)
	}
	b, _ := os.ReadFile(out.Name())
	if string(b) != "bashy\n-c\ntrue\n" {
		t.Fatalf("launcher output = %q", b)
	}
}

type cleaningFakeOCI struct {
	cleaned atomic.Int32
}

func (f *cleaningFakeOCI) Argv(_ string, _, _ []string, _ Spec) ([]string, error) {
	return []string{helperExe, helperArg, "sleep"}, nil
}

func (f *cleaningFakeOCI) Cleanup(_ context.Context) error {
	f.cleaned.Add(1)
	return nil
}

func TestBashyOCIHardenedAndTimeoutCleanup(t *testing.T) {
	dir := filepath.Join(string(filepath.Separator)+"clone", "c1")
	spec := Spec{Dir: dir, MaxRSSBytes: 2 << 30, MaxProcs: 256}
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/tmp", "NODE_ENV=production"}

	b := BashyOCI{
		Bin:          "bashy",
		Image:        "docker.io/library/node:22-slim@sha256:" + strings.Repeat("a", 64),
		Name:         "bashy-nodebuild-test1",
		AllowNetwork: false,
		Hardened:     true,
		PassPATH:     true,
	}
	got, err := b.Argv(dir, []string{"npm", "run", "build"}, env, spec)
	if err != nil {
		t.Fatal(err)
	}
	joined := " " + strings.Join(got, " ") + " "
	for _, want := range []string{
		" --pull=never ",
		" --network=none ",
		" --name bashy-nodebuild-test1 ",
		" --stop-timeout 1 ",
		" --cap-drop=ALL ",
		" --security-opt=no-new-privileges ",
		" --read-only ",
		" --tmpfs /tmp:rw,nosuid,nodev,size=512m ",
		" --unsetenv-all ",
		" --memory 2147483648 ",
		" --memory-swap 2147483648 ",
		" --pids-limit 256 ",
		" -e PATH=/usr/local/bin:/usr/bin:/bin ",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("hardened argv missing %q:\n%q", want, got)
		}
	}

	bNet := b
	bNet.AllowNetwork = true
	gotNet, err := bNet.Argv(dir, []string{"npm", "ci", "--ignore-scripts"}, env, spec)
	if err != nil {
		t.Fatal(err)
	}
	if containsArg(gotNet, "--network=none") {
		t.Fatalf("AllowNetwork=true must omit --network=none: %q", gotNet)
	}
	if !containsArg(gotNet, "--pull=never") {
		t.Fatalf("Hardened with AllowNetwork=true must still pass --pull=never: %q", gotNet)
	}

	gotPullNever, err := (BashyOCI{
		Bin:       "bashy",
		Image:     b.Image,
		PullNever: true,
	}).Argv(dir, []string{"npm", "run", "build"}, env, spec)
	if err != nil {
		t.Fatal(err)
	}
	if !containsArg(gotPullNever, "--pull=never") {
		t.Fatalf("PullNever=true must pass --pull=never: %q", gotPullNever)
	}

	// Timeout must invoke OCICleaner.Cleanup so no container lingers.
	clone := t.TempDir()
	oci := &cleaningFakeOCI{}
	res, err := Run(context.Background(), Spec{
		Dir: clone, Argv: []string{"npm", "run", "build"}, Level: LevelSandbox,
		Cap: "read", Effects: []string{"read"}, OCI: oci, Timeout: 150 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if res.Limited != "timeout" {
		t.Fatalf("Limited = %q, want timeout", res.Limited)
	}
	if oci.cleaned.Load() == 0 {
		t.Fatal("OCICleaner.Cleanup was not called on timeout")
	}

	// Host launcher env must keep cache/store overrides so bashy oci run and
	// cleanup see the same engine and storage as bashy oci info.
	for _, k := range []string{"XDG_CACHE_HOME", "BASHY_BIN_CACHE", "BASHY_ADAPTER_CACHE", "CONTAINERS_STORAGE_CONF", "CONTAINERS_CONF_OVERRIDE"} {
		if !slices.Contains(launcherEnv, k) {
			t.Fatalf("launcherEnv missing %q", k)
		}
	}
	if runtime.GOOS == "linux" && os.Geteuid() == 0 && containsArg(got, "--userns=keep-id") {
		t.Fatalf("rootful Linux must not pass --userns=keep-id: %q", got)
	}
}
