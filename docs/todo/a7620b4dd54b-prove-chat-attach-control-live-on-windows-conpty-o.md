---
id: a7620b4dd54b
kind: task
title: Prove chat attach --control live on Windows ConPTY or keep refusing it
seq: 3183
status: todo
priority: p3
labels:
    - windows
created: 2026-12-23T21:21:20.783183Z
---

Sprint 951 (story 6ee4f6878c54) shipped keyboard control on the shared control channel; chat attach --control refuses on Windows with a steer pointer because live ConPTY control is unproven there. Prove it with fixture programs (interactive shell + editor) on the Windows host, including caller-terminal restore on detach/exit/signal, then lift the refusal in pkg/chat/cmd_interact.go (controlGOOS gate).
