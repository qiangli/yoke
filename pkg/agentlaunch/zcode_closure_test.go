package agentlaunch

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestZcodeSources(t *testing.T) {
	base, override := t.TempDir(), t.TempDir()
	t.Setenv("BASHY_BIN_CACHE", base)
	t.Setenv("BASHY_ZCODE_SOURCES", "")
	if got, err := zcodeSources(); err != nil || got != filepath.Join(base, "zcode-sources") {
		t.Fatalf("default sources = %q, %v", got, err)
	}
	t.Setenv("BASHY_ZCODE_SOURCES", override)
	if got, err := zcodeSources(); err != nil || got != override {
		t.Fatalf("override sources = %q, %v", got, err)
	}
}

func TestZcodeDependencyClosure(t *testing.T) {
	t.Setenv("BASHY_ZCODE_SOURCES", "")
	if runtime.GOOS == "windows" {
		t.Skip("ZCode source target is Unix only")
	}
	root := t.TempDir()
	bin := t.TempDir()
	ctx := context.Background()
	t.Setenv("BASHY_OFFLINE", "1")
	if err := zcodeDependencies(ctx, root, "v1"); err == nil || !strings.Contains(err.Error(), "pnpm-lock.yaml") {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "pnpm-lock.yaml"), "lock")
	write(filepath.Join(root, "node_modules/.bin/tsc"), "tsc")
	write(filepath.Join(root, "node_modules/.bin/vite"), "vite")
	if err := recordZcodeInputs(ctx, root, "v1"); err != nil {
		t.Fatal(err)
	}
	if err := zcodeDependencies(ctx, root, "v1"); err != nil {
		t.Fatal(err)
	}
	if err := zcodeDependencies(ctx, root, "v2"); err == nil {
		t.Fatal("accepted another source version")
	}
	write(filepath.Join(root, "pnpm-lock.yaml"), "changed")
	if err := zcodeDependencies(ctx, root, "v1"); err == nil {
		t.Fatal("accepted changed lockfile")
	}
	write(filepath.Join(root, "pnpm-lock.yaml"), "lock")
	write(filepath.Join(root, "node_modules/.bin/tsc"), "modified")
	if err := zcodeDependencies(ctx, root, "v1"); err == nil {
		t.Fatal("accepted changed dependency")
	}
	if err := os.Symlink(bin, filepath.Join(root, "node_modules/escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := zcodeInventory(ctx, root, "v1"); err == nil {
		t.Fatal("accepted escaping link")
	}
}

func TestZcodeManagerFreeBuild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ZCode source target is Unix only")
	}
	root := t.TempDir()
	for _, dir := range []string{"node_modules/.bin", "packages/model-option-map", "packages/session-control", "packages/provider", "packages/zcode-cua", "packages/provider-node", "packages/formal-proof"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range strings.Fields("contracts dynamic-workflow adapters shared-types core dynamic-workflow-runtime i18n telemetry bootstrap tui cli") {
		if err := os.MkdirAll(filepath.Join(root, "apps/zcode-cli/packages", dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"tsc", "vite"} {
		if err := os.WriteFile(filepath.Join(root, "node_modules/.bin", tool), []byte("fixture"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// Like the real tsc: every file the project selects is compiled, and a
	// test file fails because vitest is not in the locked closure.
	bootstrap := filepath.Join(root, "apps/zcode-cli/packages/bootstrap")
	if err := os.MkdirAll(filepath.Join(bootstrap, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"tsconfig.json":        `{"include": ["src/**/*"]}`,
		"src/contract.test.ts": `import { it } from "vitest"`,
	} {
		if err := os.WriteFile(filepath.Join(bootstrap, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(root, "node")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
set -eu
test "$BASHY_OFFLINE" = 1
test "$COREPACK_ENABLE_NETWORK" = 0
test "$PATH" = "${0%/*}"
case "$1" in
 */node_modules/.bin/tsc|*/node_modules/.bin/vite|scripts/build.mjs|scripts/generate-libs.mjs) ;;
 *) exit 17 ;;
esac
if test -f src/contract.test.ts; then
 project=tsconfig.json
 if test "${2-}" = -p; then project=$3; fi
 case "$(/bin/cat "$project")" in
  *'"extends": "./tsconfig.json"'*'"**/*.test.ts"'*) ;;
  *) echo "src/contract.test.ts(1,20): error TS2307: Cannot find module 'vitest'"; exit 2 ;;
 esac
fi
echo "$PWD $*" >>"$PATH/log"
`), 0755); err != nil {
		t.Fatal(err)
	}
	if err := buildZcode(context.Background(), root, bin); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(root, "log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(log), "/apps/zcode-cli/packages/cli scripts/build.mjs\n") {
		t.Fatal(string(log))
	}
}
