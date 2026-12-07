---
id: a0eda38e4b36
kind: enhancement
title: 'flagwish: a flag a stand-in tool names but refuses (tool.NotSupported) should be counted and lead to shaping too'
seq: 3179
status: done
priority: p2
labels:
    - agents
created: 2026-12-07T07:11:31.308742Z
closed: 2026-12-07T07:15:00.758512Z
---

2026-12-06: 'bashy tar --exclude-vcs …' answers 'tar: --exclude-vcs is not supported by pure-Go coreutils' through tool.NotSupported, a different path from an unknown flag: it is not recorded in the wish log and does not name the shaping command, though it is the clearest case of another dialect's flag. tool.NotSupported lives in coreutils/tool (shared with the POSIX commands, which must not change); yoke has its call sites in cmds/. Wrap them in yoke (flagwish.NotSupported) rather than changing coreutils.
