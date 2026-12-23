package agentlaunch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/qiangli/yoke/pkg/agentlaunch/internal/zcodejs"
	"github.com/qiangli/yoke/pkg/binmgr"
)

// Keep the verified workspace dependency trees next to their source.
// Both initialization and replay use the lockfile directly.
type zcodeInputs struct {
	Source       string `json:"source"`
	Platform     string `json:"platform"`
	Node         string `json:"node"`
	Lock         string `json:"lock_sha256"`
	Dependencies string `json:"dependencies_sha256"`
}

func zcodeInventory(ctx context.Context, root, version string) (zcodeInputs, error) {
	var result zcodeInputs
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return result, err
	}
	lock, err := os.ReadFile(filepath.Join(root, "pnpm-lock.yaml"))
	if err != nil {
		return result, err
	}
	h := sha256.New()
	count := 0
	// Only paths under node_modules are dependencies. Source and generated
	// workspace outputs live alongside these directories and are not vendored.
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !strings.Contains("/"+rel, "/node_modules/") {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if filepath.IsAbs(target) {
				return fmt.Errorf("absolute dependency link %s", rel)
			}
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil {
				return err
			}
			local, err := filepath.Rel(root, resolved)
			if err != nil || !filepath.IsLocal(local) {
				return fmt.Errorf("dependency link escapes source: %s", rel)
			}
			fmt.Fprintf(h, "link %q %q\n", rel, target)
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("unexpected dependency file %s", rel)
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		sum := sha256.New()
		_, err = io.Copy(sum, f)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		fmt.Fprintf(h, "file %q %x\n", rel, sum.Sum(nil))
		count++
		return nil
	})
	if err != nil {
		return result, err
	}
	if count == 0 {
		return result, errors.New("empty ZCode dependency closure")
	}
	return zcodeInputs{version, binmgr.Platform(), zcodeNodeVersion, fmt.Sprintf("%x", sha256.Sum256(lock)), fmt.Sprintf("%x", h.Sum(nil))}, nil
}

func zcodeSources() (string, error) {
	if cache := strings.TrimSpace(os.Getenv("BASHY_ZCODE_SOURCES")); cache != "" {
		return cache, nil
	}
	base, err := binmgr.CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "zcode-sources"), nil
}

func zcodeDependencies(ctx context.Context, root, version string) error {
	name := filepath.Join(root, ".bashy-zcode-inputs.json")
	data, err := os.ReadFile(name)
	if err == nil {
		var recorded zcodeInputs
		if err = json.Unmarshal(data, &recorded); err != nil {
			return err
		}
		actual, err := zcodeInventory(ctx, root, version)
		if err != nil {
			return err
		}
		if actual != recorded {
			return errors.New("ZCode dependency inventory mismatch; restore the frozen source and dependencies")
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	cache, err := zcodeSources()
	if err != nil {
		return err
	}
	if err := zcodejs.Install(ctx, root, cache); err != nil {
		return fmt.Errorf("ZCode source dependencies: %w", err)
	}
	return recordZcodeInputs(ctx, root, version)
}

func recordZcodeInputs(ctx context.Context, root, version string) error {
	name := filepath.Join(root, ".bashy-zcode-inputs.json")
	inputs, err := zcodeInventory(ctx, root, version)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(inputs, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(root, ".zcode-inputs-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}

// Upstream's bootstrap tsconfig compiles the *.test.ts files under src, which
// import vitest without declaring it: pnpm's hoisted root install supplied it.
// The locked closure links only declared dependencies, so build the package
// without its tests, as upstream's own core package does.
const (
	zcodeBootstrapConfig = "tsconfig.bashy.json"
	zcodeBootstrapBuild  = `{"extends": "./tsconfig.json", "exclude": ["node_modules", "dist", "**/*.test.ts"]}` + "\n"
)

// Build only the workspaces in @zcode/cli's pinned dependency graph. The
// source uses node-linker=hoisted. Resolve the nearest compiler exactly as
// the workspace would, without executing shell commands from package.json.
func buildZcode(ctx context.Context, root, nodeBin string) error {
	const app = "apps/zcode-cli/packages/"
	if err := os.WriteFile(filepath.Join(root, app+"bootstrap", zcodeBootstrapConfig), []byte(zcodeBootstrapBuild), 0o644); err != nil {
		return err
	}
	for _, step := range []struct{ dir, script string }{
		{"packages/model-option-map", "tsc"},
		{"packages/session-control", "tsc -p tsconfig.build.json"},
		{app + "contracts", "tsc"},
		{app + "dynamic-workflow", "scripts/generate-libs.mjs"},
		{app + "dynamic-workflow", "tsc"},
		{"packages/provider", "tsc"},
		{"packages/zcode-cua", "tsc --noEmit -p tsconfig.json"},
		{app + "adapters", "tsc"},
		{app + "shared-types", "tsc"},
		{app + "core", "tsc"},
		{app + "dynamic-workflow-runtime", "tsc"},
		{app + "i18n", "tsc"},
		{"packages/provider-node", "tsc"},
		{app + "telemetry", "tsc"},
		{"packages/formal-proof", "vite build"},
		{app + "bootstrap", "tsc -p " + zcodeBootstrapConfig},
		{app + "tui", "tsc"},
		{app + "tui", "scripts/build.mjs"},
		{app + "cli", "scripts/build.mjs"},
	} {
		dir := filepath.Join(root, step.dir)
		args := strings.Fields(step.script)
		if args[0] == "tsc" || args[0] == "vite" {
			for d := dir; ; d = filepath.Dir(d) {
				candidate := filepath.Join(d, "node_modules", ".bin", args[0])
				if fi, err := os.Stat(candidate); err == nil && fi.Mode().IsRegular() {
					args[0] = candidate
					break
				}
				if d == root || d == filepath.Dir(d) {
					return fmt.Errorf("missing %s in ZCode closure", args[0])
				}
			}
		}
		cmd := exec.CommandContext(ctx, nodeBin, args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + filepath.Dir(nodeBin), "BASHY_OFFLINE=1", "COREPACK_ENABLE_NETWORK=0", "npm_config_offline=true"}
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("ZCode build %s %s: %w: %s", step.dir, step.script, err, out)
		}
	}
	return nil
}
