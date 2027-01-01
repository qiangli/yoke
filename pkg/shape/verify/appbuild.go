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
	Scripts              map[string]string `json:"scripts"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
}

// dependencies renders the declared dependency sets in a stable form, "" for
// none.
func (p nodePackage) dependencies() string {
	if len(p.Dependencies)+len(p.DevDependencies)+len(p.OptionalDependencies) == 0 {
		return ""
	}
	b, _ := json.Marshal([]map[string]string{p.Dependencies, p.DevDependencies, p.OptionalDependencies})
	return string(b)
}

// readPackage reads dir/package.json; a missing file is an empty package.
func readPackage(dir string) (nodePackage, error) {
	var p nodePackage
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	if err != nil {
		return nodePackage{}, fmt.Errorf("package.json cannot be read: %w", err)
	}
	return p, nil
}

var lockfiles = []string{"package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock"}

// appBuild builds the candidate in its own isolated clone, so nothing the
// build writes reaches the clone the checks are graded in. A nil check means
// the app has no build step. A non-empty reason refuses the candidate.
//
// frozen is the base's build script; it replaces the candidate's, so that a
// candidate cannot pass by weakening or removing the build (the same rule as
// for base checks). It is "" when the base has none or the candidate's spec
// was authorized.
func appBuild(ctx context.Context, o Options, frozen string) (*evidence.CheckResult, string, error) {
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
	if frozen == "" && pkg.Scripts["build"] == "" {
		return nil, "", nil
	}
	if frozen != "" && frozen != pkg.Scripts["build"] {
		if err := setBuildScript(dir, frozen); err != nil {
			return refuse("build failed: package.json cannot be read: " + err.Error() + "; restore package.json in the candidate")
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
	if want := pkg.dependencies(); want != "" {
		if reason := installedDependencies(dir, o.DepsDir, want); reason != "" {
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

// installedDependencies says why the dependencies installed in checkout cannot
// build the candidate in dir, or "" when they can.
func installedDependencies(dir, checkout, want string) string {
	where := checkout
	if where == "" {
		where = "the app's source checkout"
	}
	install := "bashy npm install --no-package-lock"
	if _, err := os.Stat(filepath.Join(dir, "package-lock.json")); err == nil {
		install = "bashy npm ci"
	}
	fix := fmt.Sprintf("verify does not download dependencies; run `%s` in %s, then verify again", install, where)
	if checkout == "" {
		return "dependencies are not installed: " + fix
	}
	if st, err := os.Stat(filepath.Join(checkout, "node_modules")); err != nil || !st.IsDir() {
		return "dependencies are not installed: " + fix
	}
	have, err := readPackage(checkout)
	same := err == nil && have.dependencies() == want
	for _, name := range lockfiles {
		a, _ := os.ReadFile(filepath.Join(dir, name))
		b, _ := os.ReadFile(filepath.Join(checkout, name))
		same = same && string(a) == string(b)
	}
	if !same {
		return fmt.Sprintf("the candidate changes the dependencies, which differ from those installed in %s; verify does not download dependencies, so it cannot build this candidate: make the change without changing dependencies or lockfiles", checkout)
	}
	return ""
}

func setBuildScript(dir, script string) error {
	path := filepath.Join(dir, "package.json")
	doc := map[string]any{}
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil {
		if err := json.Unmarshal(b, &doc); err != nil {
			return err
		}
	}
	scripts, _ := doc["scripts"].(map[string]any)
	if scripts == nil {
		scripts = map[string]any{}
	}
	scripts["build"] = script
	doc["scripts"] = scripts
	if b, err = json.Marshal(doc); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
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
