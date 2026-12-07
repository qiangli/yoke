---
id: df5d5f40cabe
kind: task
title: 'One browser hub proxies every browser and profile: /mux on 58082, profiles numbered per browser, --browser/--profile routed by the hub, extension 0.15.0 connects on install'
seq: 3171
status: done
priority: p1
created: 2026-12-06T21:29:34.029614Z
closed: 2026-12-07T01:36:16.050926Z
---

## Delivered (2026-12-06)

Through yoke 180019c4 (extension 0.15.1) and bashy 2eea80d4.

Verified: Linux and Windows on the test host, with Chrome for Testing and
with Edge: 16 of 16 real-extension tests each, including two profiles on
one hub. macOS on the dev box with the installed bashy: real Chrome (two
profiles) and Edge on the one hub, each reached by `--browser`/`--profile`.

Found and fixed on the way, each with its root cause in its commit:
a stale cached worker on an unpacked copy (the popup reloads it), no
default profile on a machine without Chrome, and the refusal close code
lost on Windows.

Open: the store upload of 0.15.1 (owner), and bashy todo a0c61945 (pin
test red; ycode and outpost still pin an older yoke).
