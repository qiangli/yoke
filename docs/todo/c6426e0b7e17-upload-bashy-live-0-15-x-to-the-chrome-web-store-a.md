---
id: c6426e0b7e17
kind: task
title: Upload bashy live 0.15.x to the Chrome Web Store and Edge Add-ons after a period of real use
seq: 3175
status: todo
priority: p2
labels:
    - release
created: 2026-12-07T05:52:47.598234Z
sprint: 651
sprint_id: 9f9ec0c8-1df1-518f-9843-991ce50f6ee4
sprint_title: 'bashy live extension: Chromium store distribution (Chrome Web Store + Edge Add-ons; Chrome and Edge on Windows and macOS)'
---

Owner decision 2026-12-06: no upload yet. The owner uses extension 0.15.1 and the one-hub bashy in real work on the dev box (Chrome, two profiles; Edge) for some time first; upload the then-current version when the owner says go.

State: store has 0.11.1 (Chrome Web Store; 0.12.0 to 0.15.1 were never uploaded). 'bashy dag chrome-ext-release' builds dist/chrome-ext/bashy-live-<version>.zip; the listing text in docs/chrome-web-store-listing.md is paste-ready for 0.15.1 (connects on install, Disconnect turns it off). The same zip goes to Edge Add-ons (kit: docs/edge-addons/listing-fields.json; no live Edge listing verified yet, Partner Center asked for account verification).

Steps when the owner says go: rebuild the zip at the current version; the owner signs in to the developer dashboard ('Verify it's you' was shown 2026-12-06; only the owner can); an agent uploads the package, pastes the changed description and host-access justification, submits for review, and records the outcome here. The live browser verbs have no file-upload action; file that gap if the package step needs it.

Fixes found during the period of use go in before the upload.
