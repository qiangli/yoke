---
id: ae2ba14019e7
kind: bug
title: 'cmds/lens TestS14EnvThroughLens is red at head: lens: env:: locator: unsupported scheme "env"'
seq: 3177
status: done
priority: p2
labels:
    - test
created: 2026-12-07T06:45:54.4106Z
closed: 2026-12-07T07:14:59.891327Z
---

Seen 2026-12-06 at yoke a1e7744e on the dev box: 'go test ./cmds/lens -run TestS14EnvThroughLens' fails at s14_env_test.go:37 (paths env: exit 1, unsupported scheme env), with and without the flagwish change to lens.go. Not bisected; could be a missing scheme registration or a venue difference. Root cause open.

## Root cause and fix (2026-12-06)

Product defect, not venue: `lens … env:` has refused its own scheme since
ec4e0cd3 (2026-11-29, "s749 M0b: move fleet records and registered
dispatch into core"). pkg/lens/provider/env.go added "env" to the locator
scheme table through a go:linkname to `yoke/pkg/ref.locatorSchemes`; that
commit moved the table to `yoke/pkg/core/ref`, the link then named a
symbol that no longer exists, resolved to a nil map, and the guard
`if refLocatorSchemes != nil` skipped the registration in silence.
Fix: pkg/core/ref exports RegisterLocatorScheme and the provider calls it;
the linkname is gone. Confirmed with the installed bashy before
(`bashy lens -t paths env:` failed) and with the package tests after.
