package verify

// The build step of an app that has one: a package.json at the root with
// scripts.build. Checks prove behaviour; without this a candidate that does
// not even compile passes any check that never builds it. Go programs (the
// cli and service kinds) are built by RunProgram and are not handled here.
//
// The verifier never downloads dependencies: nothing grants shaping that
// permission. It uses only what the principal installed in the app's own
// source checkout, never the node_modules of the candidate's workspace, which
// the agent under test could have written.
//
// What `npm run build` runs is the base's to say: scripts.build, its pre and
// post hooks, and the project .npmrc, which can skip the hooks or swap the
// shell. A candidate that changes any of them is refused, also after a contract
// review, which approves the spec and not the build. Nothing approves such a
// change yet.
//
// A build runs candidate code (scripts, vite.config, plugins), so it runs only
// under `bashy contain --net deny --dir CLONE`: no network, no home folder or
// keychains, writes only in the clone, a fresh environment. Where that
// confinement cannot run a build, the candidate is refused, never built open.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/shape/contain"
	"github.com/qiangli/yoke/pkg/shape/evidence"
	"github.com/qiangli/yoke/pkg/shape/selfbin"
)

// BuildCheck is the name of the build step in an evidence record.
const BuildCheck = "build"

const (
	buildTimeout  = 5 * time.Minute
	buildMaxRSS   = 4 << 30
	buildMaxProcs = 256
)

// buildConfinedOS is the system whose bashy contain backend can run a build.
// The image backend of the others carries no node and is outside the process
// limits.
const buildConfinedOS = "darwin"

// buildOS is the system the verifier runs on; a variable for tests.
var buildOS = runtime.GOOS

type nodePackage struct {
	Scripts  map[string]string
	declared map[string]any // the non-empty dependencyKeys
}

// dependencyKeys are the package.json fields that decide what is installed.
var dependencyKeys = []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies", "overrides"}

// dependencies renders the declared dependency sets in a stable form, "" for
// none.
func (p nodePackage) dependencies() string {
	if len(p.declared) == 0 {
		return ""
	}
	b, _ := json.Marshal(p.declared)
	return string(b)
}

// buildScripts are the scripts `npm run build` runs.
var buildScripts = []string{"prebuild", "build", "postbuild"}

// buildInputs is what a commit says the build runs and installs.
type buildInputs struct {
	scripts map[string]string
	npmrc   string                 // fileState of .npmrc
	deps    string                 // nodePackage.dependencies
	locks   [len(lockfiles)]string // fileState of each lockfile
	err     error                  // of package.json
}

// readBuildInputs reads dir. An unreadable package.json states no build step.
func readBuildInputs(dir string) buildInputs {
	p, err := readPackage(dir)
	in := buildInputs{scripts: p.Scripts, npmrc: fileState(filepath.Join(dir, ".npmrc")), deps: p.dependencies(), err: err}
	for i, name := range lockfiles {
		in.locks[i] = fileState(filepath.Join(dir, name))
	}
	return in
}

// fileState describes path without following a link: "" when it is absent.
// Two equal states are the same file.
func fileState(path string) string {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	var content string
	switch {
	case err != nil:
	case st.Mode()&fs.ModeSymlink != 0:
		content, err = os.Readlink(path)
		content = "link " + content
	case st.Mode().IsRegular():
		var b []byte
		b, err = os.ReadFile(path)
		content = "file " + string(b)
	default:
		content = st.Mode().Type().String()
	}
	if err != nil {
		// Names the path, so it equals no other file's state.
		return "unreadable " + err.Error()
	}
	return content
}

// changedBuild names what the candidate changed of the base's build, or "".
func changedBuild(base, cand buildInputs) string {
	for _, name := range buildScripts {
		was, had := base.scripts[name]
		is, has := cand.scripts[name]
		if had != has || was != is {
			return "scripts." + name
		}
	}
	if base.npmrc != cand.npmrc {
		return ".npmrc"
	}
	return ""
}

// readPackage reads dir/package.json; a missing file is an empty package.
// Keys match exactly, as npm reads them: decoding into a struct would also take
// "Scripts" for "scripts" and show the verifier another script than npm runs.
func readPackage(dir string) (nodePackage, error) {
	var p nodePackage
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, fmt.Errorf("package.json cannot be read: %w", err)
	}
	return parsePackage(b)
}

func parsePackage(b []byte) (nodePackage, error) {
	var p nodePackage
	var doc map[string]json.RawMessage
	err := json.Unmarshal(b, &doc)
		if raw, ok := doc["scripts"]; ok && err == nil {
			err = json.Unmarshal(raw, &p.Scripts)
		}
		for _, key := range dependencyKeys {
			raw, ok := doc[key]
			if !ok || err != nil {
				continue
			}
			var set map[string]any
			if err = json.Unmarshal(raw, &set); err == nil && len(set) > 0 {
				if p.declared == nil {
					p.declared = map[string]any{}
				}
				p.declared[key] = set
			}
		}
	if err != nil {
		return nodePackage{}, fmt.Errorf("package.json cannot be read: %w", err)
	}
	return p, nil
}

var lockfiles = [...]string{"package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock"}

// appBuild builds the candidate in its own isolated clone, so nothing the
// build writes reaches the clone the checks are graded in. A nil check means
// the app has no build step. A non-empty reason refuses the candidate.
//
// base is what the base commit's build runs. A base without a build step says
// nothing, so a candidate may add the first one.
func appBuild(ctx context.Context, o Options, base buildInputs) (*evidence.CheckResult, string, error) {
	dir, err := IsolatedClone(o.RepoDir, o.BaseSHA)
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir)
	if err := detach(dir, o.CandidateSHA); err != nil {
		return nil, "", err
	}
	refuse := func(reason string) (*evidence.CheckResult, string, error) {
		return &evidence.CheckResult{Name: BuildCheck, Status: evidence.StatusFail, Detail: trim(reason)}, trim(reason), nil
	}
	// The verifier reads and rewrites this file outside the confinement: a
	// link could point it anywhere.
	if st, err := os.Lstat(filepath.Join(dir, "package.json")); err == nil && !st.Mode().IsRegular() {
		return refuse("build failed: package.json is not a regular file; commit it as one")
	}
	pkg, err := readPackage(dir)
	if err != nil {
		return refuse("build failed: " + err.Error() + "; fix package.json in the candidate")
	}
	frozen := base.scripts["build"] != ""
	if !frozen && pkg.Scripts["build"] == "" {
		return nil, "", nil
	}
	if frozen {
		cand := buildInputs{scripts: pkg.Scripts, npmrc: fileState(filepath.Join(dir, ".npmrc"))}
		if what := changedBuild(base, cand); what != "" {
			return refuse(fmt.Sprintf("the candidate changes %s, which decides what the build runs; verify builds only as the current version does: restore %s in the candidate", what, what))
		}
	}

	if buildOS != buildConfinedOS {
		return refuse(fmt.Sprintf("this app has a build step and a build cannot be confined on %s yet, so it is not verified; verify it with bashy on macOS", buildOS))
	}

	// The candidate's committed or leftover node_modules is never used.
	modules := filepath.Join(dir, "node_modules")
	if err := os.RemoveAll(modules); err != nil {
		return nil, "", err
	}
	// Compared always: removing the last dependency is a change too.
	if reason := changedDependencies(base, readBuildInputs(dir), o.DepsDir); reason != "" {
		return refuse(reason)
	}
	if pkg.dependencies() != "" {
		if reason := missingDependencies(dir, o.DepsDir); reason != "" {
			return refuse(reason)
		}
		if err := os.CopyFS(modules, os.DirFS(filepath.Join(o.DepsDir, "node_modules"))); err != nil {
			return nil, "", fmt.Errorf("verify: copy installed dependencies: %w", err)
		}
	}

	missing := func(why string) (*evidence.CheckResult, string, error) {
		return refuse(fmt.Sprintf("build tool missing: npm cannot run (%s); run `bashy npm --version` to install it, then verify again", why))
	}
	npm, readable, err := buildTool(ctx)
	if err != nil {
		return missing(err.Error())
	}
	if out, ok, err := buildRun(ctx, dir, readable, npm, "--version"); err != nil {
		return refuse("the build cannot be confined, so it did not run: " + err.Error())
	} else if !ok {
		return missing(firstErrorLine(out))
	}
	out, ok, err := buildRun(ctx, dir, readable, npm, "run", "build")
	if err != nil {
		return refuse(fmt.Sprintf("build failed: `npm run build`: %v", err))
	}
	if !ok {
		return refuse("build failed: `npm run build`: " + firstErrorLine(out))
	}
	return &evidence.CheckResult{Name: BuildCheck, Status: evidence.StatusPass, Detail: "npm run build"}, "", nil
}

// buildTool finds npm (from PATH, else in bashy's managed node) and the tool
// folders the confined build may read. No candidate code runs here.
func buildTool(ctx context.Context) (string, []string, error) {
	npm, err := exec.LookPath("npm")
	node, nodeErr := exec.LookPath("node")
	if err != nil {
		empty, err := os.MkdirTemp("", "shape-build-tool-")
		if err != nil {
			return "", nil, err
		}
		defer os.RemoveAll(empty)
		ctx, cancel := context.WithTimeout(ctx, buildTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, selfbin.Resolve(os.Getenv("BASHY_SHAPE_RUNNER")), "node", "-p", "process.execPath")
		cmd.Dir = empty
		out, err := cmd.Output()
		if err != nil {
			return "", nil, fmt.Errorf("no npm on PATH and `bashy node` failed: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		node, nodeErr = strings.TrimSpace(lines[len(lines)-1]), nil
		npm = filepath.Join(filepath.Dir(node), "npm")
	}
	realNPM, err := filepath.EvalSymlinks(npm)
	if err != nil {
		return "", nil, err
	}
	// The folder of npm and, for node, its install prefix (bin, lib).
	folders := []string{filepath.Dir(realNPM)}
	if nodeErr == nil {
		real, err := filepath.EvalSymlinks(node)
		if err != nil {
			return "", nil, err
		}
		folders = append(folders, filepath.Dir(filepath.Dir(real)))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", nil, err
	}
	if u, err := user.Current(); err == nil {
		home = u.HomeDir
	}
	for _, f := range folders {
		// Never open the home folder, or a whole folder directly in it.
		if programPathInside(f, home) || filepath.Dir(f) == home {
			return "", nil, fmt.Errorf("npm is installed in %s, which a confined build may not read", f)
		}
	}
	return npm, folders, nil
}

// changedDependencies compares the candidate's declarations and lockfiles with
// the trusted source's, and says what differs, or "". The trusted source is the
// app's source checkout, where the dependencies are installed, else the base.
func changedDependencies(base, cand buildInputs, checkout string) string {
	trusted, where := base, "the current version"
	if checkout != "" {
		trusted, where = readBuildInputs(checkout), checkout
	}
	what := ""
	if trusted.err != nil || trusted.deps != cand.deps {
		what = "package.json"
	}
	for i, name := range lockfiles {
		if what == "" && trusted.locks[i] != cand.locks[i] {
			what = name
		}
	}
	if what == "" {
		return ""
	}
	return fmt.Sprintf("the candidate changes the dependencies: %s differs from %s; verify does not download dependencies, so it cannot build this candidate: make the change without changing dependencies or lockfiles", what, where)
}

// missingDependencies says why checkout has nothing to build the candidate in
// dir with, or "".
func missingDependencies(dir, checkout string) string {
	where := checkout
	if where == "" {
		where = "the app's source checkout"
	} else if st, err := os.Stat(filepath.Join(checkout, "node_modules")); err == nil && st.IsDir() {
		return ""
	}
	install := "bashy npm install --no-package-lock"
	if _, err := os.Stat(filepath.Join(dir, "package-lock.json")); err == nil {
		install = "bashy npm ci"
	}
	return fmt.Sprintf("dependencies are not installed: verify does not download dependencies; run `%s` in %s, then verify again", install, where)
}

// buildRun runs one build command on dir under `bashy contain` with no network
// and a time, memory and process limit.
func buildRun(ctx context.Context, dir string, readable []string, npm string, args ...string) (string, bool, error) {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", false, err
	}
	out, err := os.CreateTemp("", "shape-build-out-")
	if err != nil {
		return "", false, err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	argv := []string{selfbin.Resolve(os.Getenv("BASHY_SHAPE_RUNNER")), "contain", "--net", "deny", "--dir", dir}
	search := filepath.Dir(npm)
	for _, f := range readable {
		argv = append(argv, "--ro", f)
		search += string(os.PathListSeparator) + filepath.Join(f, "bin")
	}
	argv = append(append(argv, "--", npm), args...)
	res, err := contain.Run(ctx, contain.Spec{
		Dir: dir, Argv: argv, Cap: "read,write,exec,net", Effects: []string{"read", "write", "exec"},
		EnvSet:  map[string]string{"PATH": search + string(os.PathListSeparator) + "/usr/bin:/bin"},
		Timeout: buildTimeout, MaxRSSBytes: buildMaxRSS, MaxProcs: buildMaxProcs,
		Stdout: out, Stderr: out,
	})
	if err != nil {
		return "", false, err
	}
	b, err := os.ReadFile(out.Name())
	if err != nil {
		return "", false, err
	}
	if res.Limited != "" {
		return "", false, fmt.Errorf("stopped by the %s limit", res.Limited)
	}
	// 125 is bashy contain's "cannot enforce; nothing ran".
	if res.ExitCode == 125 {
		return "", false, errors.New(firstErrorLine(string(b)))
	}
	// Messages name files of the app, not of the temporary clone.
	return strings.ReplaceAll(string(b), dir+string(filepath.Separator), ""), res.ExitCode == 0, nil
}

var errorLine = regexp.MustCompile(`(?i)error|not found|cannot|failed`)

// firstErrorLine picks the line a reader needs from build output: the first
// that names an error, else the first that is not npm's own banner.
func firstErrorLine(out string) string {
	fallback := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ">") {
			continue
		}
		if errorLine.MatchString(line) {
			return line
		}
		if fallback == "" {
			fallback = line
		}
	}
	if fallback == "" {
		return "no output"
	}
	return fallback
}
