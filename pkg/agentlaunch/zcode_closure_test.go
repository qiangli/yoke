package agentlaunch

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestZcodeDependencyClosure(t *testing.T) {
	t.Setenv("BASHY_ZCODE_SOURCES", "")
	if runtime.GOOS == "windows" {
		t.Skip("ZCode source target is Unix only")
	}
	root := t.TempDir()
	bin := t.TempDir()
	ctx := context.Background()
	t.Setenv("BASHY_OFFLINE", "1")
	if err := zcodeDependencies(ctx, root, "v1", bin); err == nil || !strings.Contains(err.Error(), "missing ZCode") {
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
	write(filepath.Join(bin, "corepack"), `#!/bin/sh
set -eu
test "$*" = "pnpm install --frozen-lockfile"
mkdir -p node_modules/.bin
echo tsc >node_modules/.bin/tsc
echo vite >node_modules/.bin/vite
`)
	t.Setenv("BASHY_OFFLINE", "0")
	if err := zcodeDependencies(ctx, root, "v1", bin); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(bin, "corepack")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_OFFLINE", "1")
	if err := zcodeDependencies(ctx, root, "v1", bin); err != nil {
		t.Fatal(err)
	}
	if err := zcodeDependencies(ctx, root, "v2", bin); err == nil {
		t.Fatal("accepted another source version")
	}
	write(filepath.Join(root, "pnpm-lock.yaml"), "changed")
	if err := zcodeDependencies(ctx, root, "v1", bin); err == nil {
		t.Fatal("accepted changed lockfile")
	}
	write(filepath.Join(root, "pnpm-lock.yaml"), "lock")
	write(filepath.Join(root, "node_modules/.bin/tsc"), "modified")
	if err := zcodeDependencies(ctx, root, "v1", bin); err == nil {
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
