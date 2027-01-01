package verify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/shape/evidence"
)

// standInNPM "compiles" src/app.tsx: it fails on the word BROKEN when asked
// for the real build (vite build), and needs node_modules/dep if one is
// declared. No network, no node.
const standInNPM = `#!/bin/sh
[ "$1" = --version ] && { echo 10.0.0; exit 0; }
printf '\n> app@1.0.0 build\n> vite build\n\n'
grep -q 'vite build' package.json || exit 0
if grep -q '"dep"' package.json && ! [ -f node_modules/dep/index.js ]; then echo "error: dep not found"; exit 1; fi
[ -z "$SHAPE_TEST_SECRET" ] || { echo "error: secret visible"; exit 1; }
if [ -f probe.sh ]; then /bin/sh probe.sh || exit 1; fi
if grep -q BROKEN src/app.tsx; then echo "$(pwd -P)/src/app.tsx(1,1): error TS1005: ';' expected."; exit 2; fi
mkdir -p dist && : > dist/index.html
`

type passRunner struct{ runs *int }

func (r passRunner) RunCheck(context.Context, CheckRun) (Outcome, error) {
	*r.runs++
	return Outcome{Status: evidence.StatusPass}, nil
}

const (
	withBuild    = `{"scripts":{"build":"vite build"}}`
	withDeps     = `{"scripts":{"build":"vite build"},"dependencies":{"dep":"1.0.0"}}`
	withoutBuild = `{"scripts":{"dev":"vite"}}`
)

type appCase struct {
	base, cand map[string]string // files written at each commit
	link       map[string]string // candidate files replaced by links
	spec       string
	deps       string
}

func verifyApp(t *testing.T, c appCase) (Report, int) {
	t.Helper()
	files := map[string]string{"contract.bsh": "@effects(\"read\")\n", "checks/smoke.bsh": "true\n"}
	for k, v := range c.base {
		files[k] = v
	}
	dir := tree(t, files)
	if _, err := ygit.Init(ygit.InitOptions{Path: dir}); err != nil {
		t.Fatal(err)
	}
	commit := func() string {
		if _, err := ygit.Add(ygit.AddOptions{RepoPath: dir, All: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := ygit.Commit(ygit.CommitOptions{RepoPath: dir, Message: "v", AuthorName: "t", AuthorEmail: "t@example.invalid", AllowEmpty: true}); err != nil {
			t.Fatal(err)
		}
		r, err := ygit.RevParse(ygit.RevParseOptions{RepoPath: dir})
		if err != nil {
			t.Fatal(err)
		}
		return r.Hash
	}
	base := commit()
	for k, v := range c.cand {
		p := filepath.Join(dir, filepath.FromSlash(k))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for k, target := range c.link {
		p := filepath.Join(dir, k)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
	}
	runs := 0
	r, err := Run(context.Background(), Options{
		Home: t.TempDir(), RepoDir: dir, BaseSHA: base, CandidateSHA: commit(),
		Principal: "owner", Runner: passRunner{&runs}, Spec: c.spec, DepsDir: c.deps,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r, runs
}

// confined reports whether this system can run a build; where it cannot, the
// contract is a clear refusal.
func confined() bool { return runtime.GOOS == buildConfinedOS }

func useNPM(t *testing.T, present bool) {
	t.Helper()
	if confined() {
		bashy, err := exec.LookPath("bashy")
		if err != nil {
			t.Fatal("bashy is needed on PATH: the build runs under bashy contain")
		}
		if !present {
			bashy = filepath.Join(t.TempDir(), "no-bashy")
		}
		t.Setenv("BASHY_SHAPE_RUNNER", bashy)
	}
	bin := t.TempDir()
	if present {
		if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(standInNPM), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// No other npm or bashy is reachable, so nothing can download.
	t.Setenv("PATH", bin)
	if !present {
		return
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
}

func wantRefused(t *testing.T, r Report, runs int, parts ...string) {
	t.Helper()
	if r.Passed() {
		t.Fatalf("verdict pass, want refusal: %+v", r.Record)
	}
	if runs != 0 {
		t.Fatalf("checks ran %d times for a candidate that is not built", runs)
	}
	for _, p := range parts {
		if !strings.Contains(r.Record.Reason, p) {
			t.Fatalf("reason %q does not say %q", r.Record.Reason, p)
		}
	}
}

func TestVerifyBuildFailureIsNotVerified(t *testing.T) {
	useNPM(t, true)
	t.Setenv("SHAPE_TEST_SECRET", "x")
	r, runs := verifyApp(t, appCase{
		base: map[string]string{"package.json": withBuild, "src/app.tsx": "ok\n"},
		cand: map[string]string{"src/app.tsx": "BROKEN\n"},
	})
	if !confined() {
		wantRefused(t, r, runs, "cannot be confined")
		return
	}
	wantRefused(t, r, runs, "build failed: `npm run build`: src/app.tsx(1,1): error TS1005")

	r, runs = verifyApp(t, appCase{
		base: map[string]string{"package.json": withBuild, "src/app.tsx": "ok\n"},
		cand: map[string]string{"src/app.tsx": "still ok\n"},
	})
	if !r.Passed() || runs != 1 || r.Record.Checks[0].Name != BuildCheck {
		t.Fatalf("a building candidate: %+v", r.Record)
	}
}

func TestVerifyBuildScriptIsFrozen(t *testing.T) {
	useNPM(t, true)
	for _, weakened := range []string{`{"scripts":{"build":"true"}}`, withoutBuild} {
		r, runs := verifyApp(t, appCase{
			base: map[string]string{"package.json": withBuild, "src/app.tsx": "ok\n"},
			cand: map[string]string{"package.json": weakened, "src/app.tsx": "BROKEN\n"},
		})
		if !confined() {
			wantRefused(t, r, runs, "cannot be confined")
			continue
		}
		wantRefused(t, r, runs, "error TS1005")
	}
}

func TestVerifyWithoutBuildStepPasses(t *testing.T) {
	useNPM(t, false) // no build tool is needed
	for name, base := range map[string]map[string]string{
		"no package.json":     {"src/app.tsx": "BROKEN\n"},
		"no build script":     {"package.json": withoutBuild},
		"go module unchanged": {"go.mod": "module app\n", "main.go": "package main\n"},
	} {
		r, runs := verifyApp(t, appCase{base: base})
		if !r.Passed() || runs != 1 || len(r.Record.Checks) != 2 {
			t.Fatalf("%s: %+v", name, r.Record)
		}
	}
	// An undo returns to a recorded version without building it again.
	r, _ := verifyApp(t, appCase{base: map[string]string{"package.json": withBuild}, spec: VersionSpec})
	if !r.Passed() {
		t.Fatalf("restore: %+v", r.Record)
	}
}

func TestVerifyBuildToolMissingNamesTheFix(t *testing.T) {
	useNPM(t, false)
	r, runs := verifyApp(t, appCase{base: map[string]string{"package.json": withBuild}})
	if !confined() {
		wantRefused(t, r, runs, "cannot be confined")
		return
	}
	wantRefused(t, r, runs, "build tool missing", "`bashy npm --version`")
}

func TestVerifyBuildUsesOnlyInstalledDependencies(t *testing.T) {
	useNPM(t, true)
	app := map[string]string{"package.json": withDeps, "src/app.tsx": "ok\n", "package-lock.json": "{}\n"}

	// Not installed: refused, with the command to run and where.
	checkout := tree(t, app)
	r, runs := verifyApp(t, appCase{base: app, deps: checkout})
	wantRefused(t, r, runs, "does not download", "`bashy npm ci`", checkout)

	// node_modules in the candidate is not a substitute.
	r, runs = verifyApp(t, appCase{base: app, deps: checkout,
		cand: map[string]string{"node_modules/dep/index.js": "forged\n"}})
	wantRefused(t, r, runs, "not installed")

	installed := filepath.Join(checkout, "node_modules", "dep")
	if err := os.MkdirAll(installed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installed, "index.js"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r, _ = verifyApp(t, appCase{base: app, deps: checkout})
	if r.Passed() != confined() {
		t.Fatalf("installed dependencies: %+v", r.Record)
	}

	r, runs = verifyApp(t, appCase{base: app, deps: checkout,
		cand: map[string]string{"package-lock.json": `{"changed":true}`}})
	wantRefused(t, r, runs, "changes the dependencies")
}

// The first reason named where no build can run is that one, not a dependency
// the principal would install for nothing.
func TestVerifyBuildUnconfinedRefusesBeforeDependencies(t *testing.T) {
	useNPM(t, true)
	old := buildOS
	buildOS = "linux"
	t.Cleanup(func() { buildOS = old })
	app := map[string]string{"package.json": withDeps}
	for _, checkout := range []string{"", tree(t, app), tree(t, map[string]string{"package.json": withBuild})} {
		r, runs := verifyApp(t, appCase{base: app, deps: checkout})
		wantRefused(t, r, runs, "cannot be confined on linux")
	}
}

// A link for package.json would have the verifier write outside the clone.
func TestVerifyBuildRefusesLinkedPackage(t *testing.T) {
	useNPM(t, true)
	target := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(target, []byte(withoutBuild), 0o600); err != nil {
		t.Fatal(err)
	}
	r, runs := verifyApp(t, appCase{
		base: map[string]string{"package.json": withBuild},
		link: map[string]string{"package.json": target},
	})
	wantRefused(t, r, runs, "not a regular file")
	if b, _ := os.ReadFile(target); string(b) != withoutBuild {
		t.Fatalf("written through the link: %s", b)
	}
}

// The build runs candidate code: it reaches no file outside its clone and no
// network, and a link for package.json is refused before anything is written.
func TestVerifyBuildIsConfined(t *testing.T) {
	useNPM(t, true)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(t.TempDir(), "written")
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	for name, script := range map[string]string{
		"read outside":  "cat " + outside,
		"write outside": ": > " + probe,
		"read home":     "ls " + home,
		"network":       "curl -sf -m 5 " + server.URL,
	} {
		// The stand-in runs the probe as the app's build code would run.
		r, _ := verifyApp(t, appCase{base: map[string]string{
			"package.json": withBuild, "src/app.tsx": "ok\n", "probe.sh": script + "\n",
		}})
		if r.Passed() {
			t.Fatalf("%s: a confined build did it: %+v", name, r.Record)
		}
	}
	// The control: a probe that stays inside builds.
	r, _ := verifyApp(t, appCase{base: map[string]string{
		"package.json": withBuild, "src/app.tsx": "ok\n", "probe.sh": "ls . && : > inside\n",
	}})
	if r.Passed() != confined() {
		t.Fatalf("inside the clone: %+v", r.Record)
	}
	if _, err := os.Stat(probe); err == nil {
		t.Fatal("the build wrote outside its clone")
	}
}
