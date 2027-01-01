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

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/shape/contain"
	"github.com/qiangli/yoke/pkg/shape/evidence"
	"github.com/qiangli/yoke/pkg/shape/selfbin"
)

// BuildCheck is the name of the build step in an evidence record.
const BuildCheck = "build"

const buildTimeout = 5 * time.Minute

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

	// npm from PATH, else bashy's managed one.
	argv := []string{"npm"}
	command := "npm run build"
	if p, err := exec.LookPath("npm"); err == nil {
		argv = []string{p}
	} else {
		argv, command = []string{selfbin.Resolve(""), "npm"}, "bashy npm run build"
	}
	missing := func(why string) (*evidence.CheckResult, string, error) {
		return refuse(fmt.Sprintf("build tool missing: npm cannot run (%s); run `bashy npm --version` to install it, then verify again", why))
	}
	if out, ok, err := buildRun(ctx, dir, append(argv, "--version"), buildTimeout); err != nil {
		return missing(err.Error())
	} else if !ok {
		return missing(firstErrorLine(out))
	}
	out, ok, err := buildRun(ctx, dir, append(argv, "run", "build"), buildTimeout)
	if err != nil {
		return refuse(fmt.Sprintf("build failed: `%s`: %v", command, err))
	}
	if !ok {
		return refuse(fmt.Sprintf("build failed: `%s`: %s", command, firstErrorLine(out)))
	}
	return &evidence.CheckResult{Name: BuildCheck, Status: evidence.StatusPass, Detail: command}, "", nil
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

// buildRun runs one build command in dir with the checks' scrubbed, secret-free
// environment and a time limit. It is not a sandbox (see contain).
func buildRun(ctx context.Context, dir string, argv []string, timeout time.Duration) (string, bool, error) {
	out, err := os.CreateTemp("", "shape-build-out-")
	if err != nil {
		return "", false, err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	env := checkEnvAt(dir, filepath.Join(dir, ".shape-build-calls"))
	// npm starts node by name: its directory joins the scrubbed PATH.
	if path, err := exec.LookPath(argv[0]); err == nil {
		search := filepath.Dir(path)
		if node, err := exec.LookPath("node"); err == nil {
			search += string(os.PathListSeparator) + filepath.Dir(node)
		}
		base := "/usr/bin:/bin"
		for _, kv := range contain.Scrub(dir, nil, nil) {
			if v, ok := strings.CutPrefix(kv, "PATH="); ok {
				base = v
			}
		}
		env["PATH"] = search + string(os.PathListSeparator) + base
	}
	res, err := contain.Run(ctx, contain.Spec{
		Dir: dir, Argv: argv, Cap: "read,write,exec,net", Effects: []string{"read", "write", "exec"},
		EnvSet: env, Timeout: timeout, Stdout: out, Stderr: out,
	})
	if err != nil {
		return "", false, err
	}
	b, err := os.ReadFile(out.Name())
	if err != nil {
		return "", false, err
	}
	if res.Limited != "" {
		return "", false, fmt.Errorf("stopped by the %s limit (%s)", res.Limited, timeout)
	}
	// Messages name files of the app, not of the temporary clone. The clone is
	// reached through a link on some systems: strip the resolved path first.
	text := string(b)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		text = strings.ReplaceAll(text, real+string(filepath.Separator), "")
	}
	return strings.ReplaceAll(text, dir+string(filepath.Separator), ""), res.ExitCode == 0, nil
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
