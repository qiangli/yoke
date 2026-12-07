---
id: 36631463e867
kind: enhancement
title: 'flagwish: a yoke tool''s corrected command should start with ''bashy'' so it runs from any shell'
seq: 3178
status: done
priority: p3
labels:
    - agents
created: 2026-12-07T07:03:33.847177Z
closed: 2026-12-07T07:05:12.822157Z
---

2026-12-06: 'bashy browser --mode live --porfile 2 tabs' answers 'run: browser --mode live --profile 2 tabs'. That runs inside the bashy shell, where the tool is a builtin, but not from another shell; cobra verbs already print 'bashy todo …'. Confirm 'bashy NAME' reaches every tool that calls flagwish.Parse, then prefix it.
