#!/bin/sh
# crossvet — the cross-OS compile gate for the CI scope.
#
# THE ONE implementation. Both callers delegate here so the target list can
# never drift between them:
#   - scripts/hooks/pre-push  (automatic, once `git config core.hooksPath scripts/hooks`)
#   - dag.md's `crossvet` task (manual: `bashy dag crossvet`)
#
# Why this exists: `go test` on darwin STRUCTURALLY cannot see a build-tag
# break — a file that is //go:build !windows never compiles for windows, so a
# darwin-green suite proves nothing about the leg that ships. `go vet`
# compiles every package INCLUDING tests for the target GOOS, which is exactly
# the class of break the CI windows leg keeps catching after darwin-only local
# work (unix-only types like syscall.Stat_t in an untagged _test.go).
#
# (The js/wasip1 chmod/chgrp/chown and mv canaries are coreutils'.)
#
# Targets are the supported platforms only: windows, linux, darwin. The former
# aix fail-closed-lock canary was dropped (owner, 2026-12-10, Sprint 832): bashy
# supports only Windows, macOS and Linux, and aix is not needed for POSIX
# certification (Linux x86_64).
#
# Scope EXCLUDES the vendored external/ forks (ollama, podman): they pull cgo +
# platform backends and are upstream's to test. That is the CI scope.
#
# Usage: scripts/crossvet.sh            # windows linux darwin
#        scripts/crossvet.sh windows    # a subset, for a fast inner loop
set -e
cd "$(git rev-parse --show-toplevel)"

scripts/applet-test-coverage.sh

targets=${*:-"windows linux darwin"}
pkgs=$(go list ./... | grep -v /external/)
failed=""

for os in $targets; do
  if GOOS=$os go vet $pkgs; then
    echo "crossvet: GOOS=$os PASS"
  else
    echo "crossvet: GOOS=$os FAIL"
    failed="$failed $os"
  fi
done

if [ -n "$failed" ]; then
  echo "crossvet: FAIL —$failed"
  exit 1
fi
echo "crossvet: PASS ($targets)"
