package verify

import (
	"context"
	"fmt"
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
	review     bool // the owner reviewed the candidate's spec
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
	candidate := commit()
	if c.review {
		clone, err := IsolatedClone(dir, candidate)
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(clone)
		contract, err := (UnitReader{}).ReadContract(clone)
		if err != nil {
			t.Fatal(err)
		}
		c.spec = contract.Digest()
	}
	r, err := Run(context.Background(), Options{
		Home: t.TempDir(), RepoDir: dir, BaseSHA: base, CandidateSHA: candidate,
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
	const hooked = `{"scripts":{"prebuild":"gen","build":"vite build","postbuild":"pack"}}`
	src := map[string]string{"package.json": withBuild, "src/app.tsx": "ok\n"}
	hookedSrc := map[string]string{"package.json": hooked, ".npmrc": "fund=false\n"}
	for name, c := range map[string]struct {
		base, cand map[string]string
		reason     string
	}{
		"weakened":     {src, map[string]string{"package.json": `{"scripts":{"build":"true"}}`}, "changes scripts.build"},
		"removed":      {src, map[string]string{"package.json": withoutBuild}, "changes scripts.build"},
		"case variant": {src, map[string]string{"package.json": `{"scripts":{"build":"true"},"Scripts":{"build":"vite build"}}`}, "changes scripts.build"},
		"prebuild":     {src, map[string]string{"package.json": `{"scripts":{"prebuild":"rm -r src","build":"vite build"}}`}, "changes scripts.prebuild"},
		"postbuild":    {src, map[string]string{"package.json": `{"scripts":{"build":"vite build","postbuild":""}}`}, "changes scripts.postbuild"},
		"hook removed": {hookedSrc, map[string]string{"package.json": withBuild}, "changes scripts.prebuild"},
		"npmrc added":  {src, map[string]string{".npmrc": "script-shell=/usr/bin/true\n"}, "changes .npmrc"},
		"npmrc edited": {hookedSrc, map[string]string{".npmrc": "ignore-scripts=true\n"}, "changes .npmrc"},
	} {
		// A contract review approves the spec, never what the build runs.
		for _, reviewed := range []bool{false, true} {
			app := appCase{base: c.base, cand: map[string]string{}}
			for k, v := range c.cand {
				app.cand[k] = v
			}
			if reviewed {
				app.cand["checks/smoke.bsh"] = "true # changed\n"
				app.review = true
			}
			t.Run(fmt.Sprintf("%s reviewed=%t", name, reviewed), func(t *testing.T) {
				r, runs := verifyApp(t, app)
				if reviewed && r.Record.SpecFrom != SpecFromCandidate {
					t.Fatalf("the review did not apply: %+v", r.Record)
				}
				wantRefused(t, r, runs, c.reason)
			})
		}
	}

	// Unchanged hooks and .npmrc are not a change, and an app gaining its
	// first build step is built.
	for name, c := range map[string]appCase{
		"unchanged": {base: hookedSrc, cand: map[string]string{"src/app.tsx": "ok\n"}},
		"first build": {base: map[string]string{"package.json": withoutBuild},
			cand: map[string]string{"package.json": withBuild, "src/app.tsx": "ok\n"}},
	} {
		r, _ := verifyApp(t, c)
		if r.Passed() != confined() {
			t.Fatalf("%s: %+v", name, r.Record)
		}
	}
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

// The declarations and lockfiles are compared with the trusted source always,
// also when the candidate declares nothing.
func TestVerifyBuildRefusesChangedDependencies(t *testing.T) {
	useNPM(t, true)
	installed := map[string]string{"package.json": withDeps, "node_modules/dep/index.js": "installed\n"}
	locked := map[string]string{"package.json": withBuild, "package-lock.json": "{}\n"}
	outside := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(outside, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]appCase{
		"last dependency removed": {base: map[string]string{"package.json": withDeps},
			cand: map[string]string{"package.json": withBuild}, deps: tree(t, installed)},
		"removed, no checkout": {base: map[string]string{"package.json": withDeps},
			cand: map[string]string{"package.json": withBuild}},
		"lockfile changed":              {base: locked, cand: map[string]string{"package-lock.json": `{"changed":true}`}, deps: tree(t, locked)},
		"lockfile changed, no checkout": {base: locked, cand: map[string]string{"package-lock.json": `{"changed":true}`}},
		"empty lockfile added": {base: map[string]string{"package.json": withBuild},
			cand: map[string]string{"yarn.lock": ""}},
		"lockfile linked": {base: locked, link: map[string]string{"package-lock.json": outside}, deps: tree(t, locked)},
		"peer dependency added": {base: map[string]string{"package.json": withBuild},
			cand: map[string]string{"package.json": `{"scripts":{"build":"vite build"},"peerDependencies":{"x":"1"}}`}},
	} {
		t.Run(name, func(t *testing.T) {
			r, runs := verifyApp(t, c)
			if !confined() {
				wantRefused(t, r, runs, "cannot be confined")
				return
			}
			wantRefused(t, r, runs, "changes the dependencies")
		})
	}

	// No dependencies and no change: no node_modules needed.
	for name, c := range map[string]appCase{
		"no checkout":      {base: locked},
		"checkout":         {base: locked, deps: tree(t, locked)},
		"empty dependency": {base: map[string]string{"package.json": `{"scripts":{"build":"vite build"},"dependencies":{}}`}, cand: map[string]string{"package.json": withBuild}},
	} {
		r, _ := verifyApp(t, c)
		if r.Passed() != confined() {
			t.Fatalf("%s: %+v", name, r.Record)
		}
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
	if !confined() {
		// The early refusal: installing would not help here.
		wantRefused(t, r, runs, "cannot be confined")
		return
	}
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
