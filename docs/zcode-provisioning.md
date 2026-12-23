# ZCode and GLM routing

ZCode is the default CLI for GLM requests. `glm` selects `zcode-glm-5.3`;
`glm:glm-5.3` and `glm:glm-5.3-flash` select the matching ZCode bindings.
The retired `glm:glm-5.2` also routes to ZCode when retirement is explicitly
allowed. An explicit `opencode-glm-*` name or `opencode:glm-*` binding
still selects OpenCode. OpenCode is the general purpose and local model CLI.

The [official v4.0.0 release](https://github.com/zai-org/ZCode/releases/tag/v4.0.0)
has desktop installers but no standalone CLI archive. The fleet pins the
[official source](https://github.com/zai-org/ZCode/tree/a4b4445141eb7d3b3e99eada9292775383bfc44e)
at commit `a4b4445141eb7d3b3e99eada9292775383bfc44e`. The codeload archive's
SHA-256, computed after downloading the complete archive, is
`8182ac32cfcb42c046648d20d6dd5ef04d9fef4f9deed5329390aa10581c0629`.
Binmgr verifies that digest before extraction. The provisioner then uses
Node.js 24.14.0 and the repository's pnpm 10.33.2 pin to build the official
`@zcode/cli` target. Its cached launch script invokes the provisioned Node.js.

The source pin covers macOS and Linux on arm64 and amd64. Other platforms
fail with the missing asset and the `BASHY_TOOL_BINARY_ZCODE` explicit override;
to add one, verify the source build on that target and add its platform pin.
The GLM API key is resolved from the existing `zai` secret reference and
projected as `ZCODE_API_KEY` for the child process; it is never stored in the
tool definition.

## Markdown native memory regression

On fresh builds and cache hits, yoke patches the generated TUI to reuse one
OpenTUI `SyntaxStyle` per built-in theme. The pinned ZCode Markdown component
otherwise creates a native style on each render without destroying it. Dropping
the JavaScript wrapper leaves the native allocation live. The two theme objects
are stable for the process lifetime. Recheck that assumption on source upgrades.

Run the following with the managed Node and the built source tree. The test
uses the actual theme factory and native module without sending a model request.
It checks style identity across 10,000 alternating calls and prints physical
footprint on macOS. An optional second argument selects a saved TUI bundle
for a before/after comparison against the same dependencies.

```sh
node --expose-gc pkg/agentlaunch/testdata/zcode-markdown.mjs "$root/apps/zcode-cli/packages/tui"
```
