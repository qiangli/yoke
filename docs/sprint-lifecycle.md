# Sprint lifecycle

`bashy sprint` separates the lifecycle of a cross-repository initiative from
the lifecycle of its individual `weave` workers.

```text
start ──> running ──> pause ──> resume ──> running ──> end ──> done
                    (handoff)    (pickup)                (drain + gate)
```

## Common workflow

```sh
bashy sprint start 45 --owner current-manager --for 4h
bashy sprint pause 45 -m "current result; next action; blocker"
bashy sprint resume 45 --owner next-conductor
bashy sprint end 45 --gate 'go test ./...'
```

- `start` claims the conductor lease and opens a time box.
- `pause` requires a continuity note, releases the conductor lease, and leaves
  linked workers untouched. It is a conductor transition, not a worker-state
  transition.
- `resume` claims the lease and prints the saved continuity note immediately.
  It does not restart workers because `pause` did not stop them.
- `end` is deliberately strict. It parks linked working agents into resumable
  `paused` states, rejects missing or half-allocated runs, checks linked
  repositories are committed/pushed/pinned, requires a passing gate, closes
  the time box, releases the lease, and moves the card to `done`.

`end` has no `--force` or `--no-verify`: an ended sprint is an audited terminal
state, not merely a clock that stopped. Use `sprint stop` when closing only the
current time box, including an explicitly recorded unverified stop.

## Compatibility vocabulary

The lower-level verbs remain available:

- `handoff` is the primitive beneath `pause`; unlike `pause`, its note remains
  optional for compatibility.
- `take` is the primitive pickup operation; `resume` adds immediate continuity
  display.
- `stop` closes one cadence cycle and does not move the card to `done`.
- `abort` is the emergency teardown path and is not a normal lifecycle step.

The board is the quick machine-global continuity record. A detailed recovery
note may still live in the relevant repository and should be referenced from
the sprint continuity message.

## Todo and story states

A todo becomes a story when a sprint manages it: it is reviewed, prepared and
ready to be worked. It is the same record throughout; there is no separate
story type.

```text
todo ──> ready (story) ──> in progress ──> submitted ──> done
                ^                                   └──> deferred / won't do
                └──────────── reopened ─────────────────────┘
```

| Step | Stored status | The one command that sets it |
|---|---|---|
| todo | `todo` | `bashy todo add` |
| ready (story) | `ready`, with who prepared it, when, and a digest of its text | `bashy todo prepare ID` |
| in progress | `assigned` or `doing` | `bashy sprint claim`, `bashy sprint assign` |
| submitted | `submitted`, with who handed it in and when | `bashy sprint submit N ID -m "evidence"` |
| done | `done` | `bashy sprint accept N ID` (the manager) |
| deferred, or won't do | `wontfix`, with the reason in the notes | `bashy todo status ID wontfix --reason "TEXT"` |
| open again | `todo` | `bashy todo status ID todo`, then prepare it again |

- Dispatch takes only ready stories: `sprint claim` and `sprint assign`
  refuse a story that is not ready, and `take`, `start` and `handoff --to`
  refuse a sprint whose open stories still wait to be prepared. Editing a
  ready story's text returns it to `todo`.
- `todo status` and `todo add` refuse `ready` and `submitted`: each has the
  one writer in the table, so its record cannot be skipped.
- `assigned` and `doing` are both "in progress". A rejected submission
  returns to `doing`; a claim sets `assigned`.
- Deferred and won't do are one state. A deferral that never comes back is a
  won't-do, and the reason says which it is. `wontfix` refuses to close
  without `--reason`; the reason is appended to the item's notes with who
  decided and when, and stays there if the item is reopened.
- `done` is reached only through `sprint accept`. `todo done` refuses a
  story.
- A story leaves a sprint with `bashy todo edit ID --sprint 0` (or another
  sprint number) and is a plain todo again.

`ready` and `submitted` came with Sprint 908; the required reason on
`wontfix` was added on 2026-12-16. `blocked` and `known` are unchanged.
