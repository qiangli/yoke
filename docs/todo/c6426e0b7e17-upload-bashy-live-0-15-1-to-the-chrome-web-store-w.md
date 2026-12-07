---
id: c6426e0b7e17
kind: task
title: Upload bashy live 0.15.1 to the Chrome Web Store (waits on the owner's sign-in)
seq: 3175
status: todo
priority: p1
labels:
    - release
created: 2026-12-07T05:52:47.598234Z
---

2026-12-06: zip built with 'bashy dag chrome-ext-release' (dist/chrome-ext/bashy-live-0.15.1.zip); listing text in docs/chrome-web-store-listing.md is paste-ready. The developer dashboard shows 'Verify it's you' for the owner's Google account; only the owner can sign in. After that an agent uploads the package, pastes the changed description and host-access justification, and submits for review. The live browser verbs have no file-upload action, so the package step may need one (file it if so). No Edge Add-ons listing exists; Edge installs from the Chrome Web Store.
