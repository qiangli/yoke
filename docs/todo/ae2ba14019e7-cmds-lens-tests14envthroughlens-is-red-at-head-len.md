---
id: ae2ba14019e7
kind: bug
title: 'cmds/lens TestS14EnvThroughLens is red at head: lens: env:: locator: unsupported scheme "env"'
seq: 3177
status: todo
priority: p2
labels:
    - test
created: 2026-12-07T06:45:54.4106Z
---

Seen 2026-12-06 at yoke a1e7744e on the dev box: 'go test ./cmds/lens -run TestS14EnvThroughLens' fails at s14_env_test.go:37 (paths env: exit 1, unsupported scheme env), with and without the flagwish change to lens.go. Not bisected; could be a missing scheme registration or a venue difference. Root cause open.
