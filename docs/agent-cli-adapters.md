# Agent-CLI adapters: shaped Bash# adapters over a thin core

Status: Sprint 584 delivered the MVP cut below (operator direction: KISS/MVP).
Plan and research: `docs/sprint-agent-cli-adapters-plan.md`.

## What shipped (MVP)

- Seeded **rosters** (`pkg/fleet/roster.go`, `baseline/rosters/`): `weave` default
  fleet = genie, claude, codex, opencode, agy, muse, zcode; `roles` = conductor,
  reviewer, qa, release, meet-secretary, sdlc-conductor-fallback. Read by weave,
  chat, meet, sota, sdlc; Go literals remain only as seeds-off fallbacks.
- `cli.launch.unsafe` (canonical kill-switch + value-qualified flags) seeded per
  tool; the core guard also matches value flags (`--mode yolo`).
- cligw decoder / stdin format / gateway and effort argv declared in tool YAML; a
  ratchet test keeps tool-name branches out of `pkg/cligw`.
- `builtin: true` (ycode/genie); `BASHY_FLEET_SEEDS=off` now drops third-party
  tool contracts (`roster` keeps them for fixture rings).
- `weave fleet` checks the binary a launch actually runs (managed pin, override,
  or the tool behind a setup shell).
- AWS Bedrock as opt-in seeds (`models/bedrock-*`, `agents/*-bedrock-*`) with
  model-scoped `env` (provider switches only; credential and BASHY_/WEAVE_ names
  are dropped) and `credential_env aws-bedrock: AWS_BEARER_TOKEN_BEDROCK`. Not
  verified live; needs a short-term Bedrock key on a test host.
- S586: the short-term key is minted per launch on the host. A `secrets.map`
  line may be `NAME=!CMD` (a command whose stdout is the value, never cached),
  and `examples/bedrock-key` is a registered Bash# command that mints a Bedrock
  key from the host's AWS credentials: `AWS_BEDROCK_API_KEY=!bashy bedrock-key`.
  genie gets an agent seed (`ycode-bedrock-glm-5`).

Deferred (follow-ups, not MVP): the per-tool `.bsh` hook runner below — the
existing code-outer `.bsh` records (`pkg/fleet/bsh.go`, a script whose stdout is
the record) plus `cli.launch.setup` already let an operator shape a tool without
a release; `env_markers` wiring (waits for S575 S1, `detect.go` is in the core
build); native Bedrock client (B2).

Delivered (Sprint 646 O2): the `auth` (`check_exec`, `ok_match`,
`lane_args`, `token_ref`) and `config_dir_env` fields, declared per tool in
`github.com/dhnt/fleet tools/{claude,codex,agy,muse}.yaml`. The
`chat/delegate_guard.go` subscription switches are gone: the probe, the
success matchers and the lane pinning all read from the asset, and
`weave/booth.go` prefers the declared `config_dir_env` over its derived
`TOOLNAME_CONFIG_DIR` fallback. `bashy agents workers` reports the honest
worker state (ok/missing/expired/plan-limit/offline) from the same checks,
with a `--probe` mode that records alerts for Sprint 620 comms delivery.

The rest of this document is the original D0 design, kept as the target.

## Problem

A third-party agent CLI (claude, codex, opencode, agy, muse, zcode, aider, ...) is
described twice: as data in `github.com/dhnt/fleet tools/<name>.yaml`, and as Go branches
on its name in about thirty non-test files (unsafe flags, stream decoders, stdin
message shape, auth checks, config-dir env, role defaults, env sniffing, install
recipes). The Go copy contradicts the rule stated in `pkg/fleet/embed.go`
("no vendor knowledge in code") and drifts: muse and zcode are full catalog
entries yet absent from half the Go tables. Adding or fixing a tool needs a bashy
release, which is fish, not a rod.

## Rules

1. **Native default first.** A tool's own default model and subscription/login
   (claude subscription, codex ChatGPT login, agy Google sign-in, `muse login`,
   opencode's own provider config, zcode Z.ai key) is the supported default. A launch
   with no bound model, or with the tool's native seed model, renders exactly what it
   renders today. Other LLM providers (AWS Bedrock, the model door, any
   OpenAI-compatible endpoint) are opt-in per-agent bindings and never rewrite the
   native path.
2. **Mechanism in Go, knowledge in assets.** Go may name a tool only in the frozen
   recognition fallback (below) and in tests. Everything else is read from the
   catalog.
3. **Safety is enforced on the result, not on the adapter's word.** Adapters declare;
   the core checks the final argv/env.
4. **Seeds, not built-ins.** Third-party tool contracts are seed data the operator can
   override or drop. Only genie/ycode is built in (`builtin: true`).

## Layers

```
core (Go, no vendor names)       adapter (asset, shapeable)
-------------------------------  -----------------------------------------
catalog rings + overlay merge    tools/<name>.yaml   declarative contract
managed binary pinning (binmgr)  tools/<name>.bsh    optional Bash# hooks
credential firewall + grants                         (+ embedded skill face)
unsafe guard / ReadOnly / attended
containment decision
generic event decoders
hook runner + trust check
defaults record lookup
```

The ring order is unchanged: embedded < shared (`BASHY_TOOLS_PATH`) < org overlay <
local (`BASHY_TOOLS_DIR`/`BASHY_FLEET_DIR`). An adapter's YAML and `.bsh` resolve as
a pair from the same ring; an overlay that replaces one keeps the other unless the
overlay names it.

## Declarative contract: additions to `cli.launch`

Existing fields stay (`exec`, `steer_exec`, `fork_exec`, `acp_exec`, `warm`,
`events_*`, `session_env`, `credential_env`, `key_env`, `env`, `setup`,
`version_probe_exec`, `trust_preseed`, `trust_clear`, `auth_hint`, `usage_signals`,
`integration`). New fields, each replacing a named Go table:

| Field | Shape | Replaces |
|---|---|---|
| `builtin` | bool (tool level) | `chat.firstPartyTool`, ycode special cases |
| `unsafe` | `{args: [..], values: {flag: [vals]}, position: before\|after}` | `agentlaunch.SeededProfiles.UnsafeArgs`, `canonicalUnsafeFlag` |
| `headless_args` | argv fragment | `SeededProfiles.Args` (fallback profile) |
| `effort` | `{args: "--effort {effort}"}` or `{env: "X={effort}"}` | `cligw` effort args, `GENIE_EFFORT` |
| `stdin_format` | `stream-json-user` \| `raw` \| `none` | `cligw/session.go` message shape |
| `gateway_args` | `{system_prompt, tools_off, telemetry_off, new_project}` fragments | `cligw/worker.go` per-tool argv |
| `decoder` | `{kind: jsonl-type\|jsonl-path\|text, text_path, final_path, done}` | `chat/streamdecode.go` muse/agy decoders |
| `auth` | `{check_exec, ok_match, lane_args}` (keeps `auth_hint`) | `chat/delegate_guard.go` |
| `config_dir_env` | env name | `weave/booth.go` `*_CONFIG_DIR` cases |
| `env_markers` | (exists, now read) | `fleet/detect.go`, `sdlc.normalizeAgentName` |
| `os` | `{darwin: {...}, windows: {...}}` overrides | codex-on-darwin branches |

Unknown fields fail validation (`bashy tool verify`), so a typo is loud.

## Hooks: `tools/<name>.bsh`

Optional. Used only for behavior data cannot express. One Bash# file, two faces
(the `brainstorm.bsh` precedent): an executable body with subcommands and an embedded
` ~~~skill as guide ` block that tells an agent how the tool works and how to shape
it. `bashy --bashsharp tools/<name>.bsh --skill` prints the guide.

| Hook | Called with | Must output | Used by |
|---|---|---|---|
| `setup PROVIDER MODEL` | env: `STATE_DIR`, `BASE_URL`, granted credential | exit 0; files only under `STATE_DIR` | launch, only when a non-native provider is bound |
| `auth-check` | none | JSON `{ok, detail}` | `delegate_guard`, `weave fleet --auth` |
| `probe` | none | JSON `{version, ok}` | `weave fleet --probe`, `tool verify` |
| `install` | `VERSION` | exit 0 | `bashy tool install` when no `managed` recipe |
| `decode-event` | one event line on stdin | JSON `{kind, text, done, fail}` | only when `decoder.kind: hook` |
| `detect` | env snapshot on stdin | `yes`/`no` | harness recognition beyond `env_markers` |

Contract rules: hooks are non-interactive, bounded by the tool's watchdog, receive the
already-scrubbed environment plus their explicit grant, and their outputs are checked
by the core (for `setup`, the subsequent argv/env go through the unsafe guard and the
firewall like any other launch). A missing hook means "use the declarative field or
the core default". The hook contract carries a version (`adapter: 1`); the core
refuses a newer major.

`decode-event` runs per line and is the slow path; the named Go decoders cover
claude, codex, opencode, agy and muse today and stay the default.

## Trust

| Ring | Rule |
|---|---|
| embedded | ships with the binary; trusted as the binary is |
| shared / org | the `.bsh` is pinned by sha256 in the YAML (`adapter_sha256`); mismatch refuses the hook and `tool verify` reports it |
| local | runs only after `bashy shape` approval (`wish -> verify -> preview -> approve -> undo`, `pkg/shape`); approval records the hash |

A hook can never widen safety: it cannot set `BASHY_ALLOW_UNSAFE_AGENT_LAUNCH`, cannot
receive a credential the model binding did not grant, and its argv/env output is
guarded as a whole.

## Defaults as data

A seeded `defaults` record (fleet kind, overlayable) replaces the Go defaults:

```yaml
weave_fleet: [genie, claude, codex, opencode, agy, muse, zcode]
roles: {conductor: claude, release: claude, reviewer: codex, qa: codex}
meet_secretary: claude
sdlc_conductor_fallback: codex
```

Each favored tool resolves to its native default agent. Readers:
`weaveDefaultFleet`, `chat.roleDefaults`, `meet.go` secretary, `sota.go`,
`sdlc.DefaultConductorAgent`. Help text renders from the record.

## Recognition

`fleet/detect.go` keeps its frozen fallback table (a retired harness must still be
recognized) and adds catalog `env_markers` in front. `sdlc` normalization uses catalog
`aliases`. Markers are added only from observed env, never guessed.

## Mechanism -> seed (closes the C5 open point)

`pkg/fleet/kinds.go` registers tools as `Mechanism: true`, so `BASHY_FLEET_SEEDS=off`
cannot drop third-party contracts. A4 splits the kind: tools with `builtin: true`
stay mechanism; all others become seeds. Regression: with seeds off only genie/ycode
resolve, and the native agents still render byte-identical argv/env with seeds on.

## Optional providers: AWS Bedrock (B1)

Model seeds `provider: aws-bedrock` with `bedrock-runtime` (cross-region profiles,
Guardrails) or `bedrock-mantle` (`/v1/models`, server tools) endpoints, per-tool `ids:`.
Credential: bearer (`api_key_ref: aws-bedrock` -> `credential_env`
`AWS_BEARER_TOKEN_BEDROCK`), or SigV4/profile via a multi-name grant built on
`fleet.AccountSelection`. Per-tool `setup aws-bedrock` hooks: claude env
(`CLAUDE_CODE_USE_BEDROCK=1`, `AWS_REGION`), codex `config.toml` `model_provider`,
opencode `amazon-bedrock` block, zcode `provider_config.json` on the runtime
`/openai/v1` URL, agy via a gateway, muse declares unsupported. B1 also moves
`AWS_PROFILE`/`AWS_REGION`/`CLAUDE_CODE_USE_*` from implicit passthrough to the grant.

## Delivery order and gates

A1 schema + defaults record (additive, no behavior change) -> A2 hook runner + trust
-> A3 per-area migration (one commit per area; a Go table is removed only when adapter
fixtures reproduce its behavior) -> A4 mechanism split -> B1. Gates per story:
`GOWORK=off go test` for touched packages, adapter fixtures (rendered argv/env/setup
per tool x provider; recorded event streams), `script/layer-gate.sh`, and a shrink-only
ratchet counting third-party tool-name literals in non-test Go. Pin bumps run the full
yoke suite and bashy `make test` + `make test-bash` 86/86 on the remote test host.
A3 is sequenced after S575 S1 (fleet leaves the cert build).

### ZCode offline rebuild

An initial connected managed launch provisions the pinned source and Node
runtime, stages dependencies directly from the lockfile and records
`.bashy-zcode-inputs.json` inside the extracted source tree. The inventory
binds the source revision, native platform, Node version, lockfile hash and
the contents and relative links of the workspace dependency trees. Use a
fresh cache when migrating a legacy installation without this inventory.

For an offline rebuild, preseed both `zcode/<revision>` and `node/<version>`
from the initialized Bashy binary cache on the same platform. Preserve hidden
files, relative links and executable modes. Set `BASHY_OFFLINE=1`. The build
runs the pinned Node executable directly with local TypeScript, Vite and
esbuild inputs. Missing or modified dependencies fail before compilation.
The model provider used after launch is separate from CLI provisioning.

For gate verification use a disposable copy in a network-disabled sandbox.
Omit the generated wrapper and `apps/zcode-cli/packages/cli/dist/zcode.cjs`
from the copy. With `BASHY_BIN_CACHE` pointing at the copy, run
`BASHY_OFFLINE=1 YOKE_LIVE_ZCODE_REBUILD=1 go test -count=1 ./pkg/agentlaunch -run '^TestZcodeSourceRebuildSealed$'`.
The check rejects a warm CLI, rebuilds from the inventory, rechecks the
dependency tree and runs the new executable with `--version`.

The native loader stores verified archives in `zcode-sources` under the
Bashy binary cache by default. Set `BASHY_ZCODE_SOURCES` to override that
directory with an archive cache outside the source checkout.
The direct loader follows the CLI workspace links and peer snapshots in the
pinned v9 lockfile, verifies SHA-512 archive digests, and applies the
SHA-256-pinned workspace patches with exact hunk checks. Only a connected
initialization downloads missing archives. For a sealed cold build, supply
the archive cache, clean pinned source and pinned Node runtime on the
matching native platform. The loader refuses absent or altered inputs and
never falls back to a package manager. Set `BASHY_OFFLINE=1` during cold-build verification.
