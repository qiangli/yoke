package python

import (
	"testing"

	"github.com/qiangli/yoke/pkg/binmgr"
)

func TestUvEnvAddsMuslOnlyWhenNeeded(t *testing.T) {
	env := uvEnv([]string{"A=1"})
	if needsMusl() {
		if len(env) != 3 || env[1] != "UV_LIBC=musl" {
			t.Fatalf("uvEnv on a musl host = %q", env)
		}
	} else if len(env) != 1 {
		t.Fatalf("uvEnv on a glibc/non-linux host = %q", env)
	}
}

func TestUvToolNameAndMuslPins(t *testing.T) {
	if got := uvToolName(false); got != "uv" {
		t.Fatalf("uvToolName(false) = %q, want uv", got)
	}
	if got := uvToolName(true); got != "uv-musl" {
		t.Fatalf("uvToolName(true) = %q, want uv-musl", got)
	}
	for _, plat := range []string{"linux/amd64", "linux/arm64"} {
		sha, ok := binmgr.PinnedSHA256(uvToolName(true), MuslUvVersion, plat)
		if !ok || len(sha) != 64 {
			t.Fatalf("missing or invalid uv-musl pin for %s@%s/%s: %q (ok=%v)", uvToolName(true), MuslUvVersion, plat, sha, ok)
		}
		if glibc, ok := binmgr.PinnedSHA256(uvToolName(false), DefaultVersion, plat); ok && glibc == sha {
			t.Fatalf("uv-musl pin for %s equals glibc uv pin (%s)", plat, sha)
		}
	}
}
