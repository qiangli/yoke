# bashy live Chrome extension

Lets `bashy browser --mode live` drive **this** Chrome — your real,
logged-in profile — through a local WebSocket to `bashy browser hub`.
(The download folder `ycode-chrome-ext` keeps its pre-bashy name so an
extension loaded from it keeps working; the manifest name is `bashy live`
since 0.11.0.)

## Local visit history

By default, bashy records the address, title and time of web pages you
open while the extension is connected or navigate to with bashy's browser
tools. This history stays on this machine. Genie uses repeated visits to
shape your apps. Run `bashy shape auto off` to stop recording and automatic
shaping. Existing history remains on your computer.

The extension skips private windows. Bashy omits login information,
query strings and fragments from web addresses.

## License

Apache-2.0. The bytes here are embedded in the bashy binary
(`go:embed all:extension`). No third-party JavaScript, no minified
bundles.

## Install (one-time)

1. Run `bashy browser setup live`. It extracts the extension to
   `~/Downloads/ycode-chrome-ext/`, opens `chrome://extensions`, opens
   the folder, and copies its path to the clipboard (`--no-open` skips
   the desktop actions).
2. In `chrome://extensions`, turn on **Developer mode**, then drag the
   folder onto the page (or **Load unpacked** and paste the path).
3. Nothing more: the extension connects by itself when it is installed.
   Its popup has **Disconnect**, and **Connect this tab** to pick a tab by hand.

Developer mode + Load unpacked is the one human step left; it goes away
with the Chrome Web Store listing. Once `live.ChromeWebStoreURL` is set,
`bashy browser setup live` opens the store page instead, and
`--unpacked` keeps this path for development. The `chrome-ext-release`
dag target builds the upload zip; the listing text, permission
justifications and operator steps are in `docs/chrome-web-store-listing.md`
and the privacy policy in `docs/browser-extension-privacy.md`.

A store install is updated by the store: the extension reports its
install type in `_hello`, and the hub hot-reloads only unpacked
(`development`) copies.

## After install

- The extension connects when it is installed and stays connected until
  you press Disconnect: it reconnects by itself after a Chrome restart, a
  worker restart, or a hub restart (a periodic alarm retries while the
  hub is down).
- Every browser and every profile connects to the one hub on 58082
  (`/mux`) and all stay connected at once. The hub numbers a browser's
  profiles 1, 2, 3 … the first time each connects; the popup shows the
  number and `bashy browser --browser edge --profile 2 …` reaches it.
- A hub older than that has no `/mux`: the extension then uses `/ws` on
  its browser's own port (brave 58081, chrome 58082, edge 58084), where
  one profile connects at a time (the popup shows "waiting" in the
  others; Connect takes the hub over).
- Upgrades are zero-touch: when an older extension connects, the hub
  refreshes `~/Downloads/ycode-chrome-ext/` from the binary and asks the
  extension to reload; it reconnects running the new code. (Extensions
  older than 0.8.0 cannot self-reload — reload them once at
  `chrome://extensions`.)

## The Shape button

The popup's **Shape** button sends the tab you are looking at to an agent:
the browser, the tab id, its address and title, and the note you typed
(optional, multi-line; the hub cuts it at 8 KB and the status line says
so). **To** names the agent and is remembered; left empty, the message
goes to your most recent live `bashy chat` session, or to your own
`bashy inbox` when there is none. The line under the button says where it
went.

Nothing new carries it. An agent with a live chat session is steered, as
by `bashy chat steer`; any other registered agent finds it in its DM room
with you (`bashy inbox`). The hub does the routing (`cmds/browser/shape.go`
in the Go tree), and accepts the press only from an extension origin.

## Wire protocol

Plain JSON over WebSocket; not MCP. See `protocol.go` in the parent Go
package. The extension talks only to `ws://127.0.0.1:<port>/ws`.

Completed page loads send a local `_visit` frame with the address and
title. The hub timestamps it locally and sends no reply.

The Shape button sends
`{"id":0,"method":"shape","result":{nonce,tab_id,url,title,note,to,browser}}`,
answered by `{"id":0,"method":"_shape_result","params":{nonce,ok,status,error,…}}`
(`shape.go`). A hub older than 0.12.0 ignores it and the popup reports
that after 30 seconds.

Since 0.13.0 the popup has a **Who shapes this** picker. It asks the hub
with `{"id":0,"method":"shape_handoff","result":{nonce,op,id}}` and is
answered by `{"id":0,"method":"_shape_handoff","params":{nonce,ok,…}}`:
`op` is `agents` (the choices, and the person's own requests with their
states), `approve` or `deny` (the decision on a candidate). A press on a
picked agent adds `who` (the choice id) to the `shape` frame. The list is
the hub's data: the extension names no agent. A hub without the picker
does not answer and the popup shows the typed recipient only.

Since 0.14.0 a request that waits for one of the person's own assistants
may carry `launch` (`url`, `text`, `prefilled`, `hint`) in the hub's
answer. The row then has **Open in my assistant**: the popup copies `text`
first when `prefilled` is false, then asks the worker
(`ycode-live:open-assistant`) to open `url` beside the current tab, in
split view where Chrome has it. The worker opens only an https address
(loopback http for tests), as a top-level tab, and types or sends nothing
there.

## Files

- `manifest.json` — Manifest V3 declaration, permissions, popup.
- `background.js` — service worker; owns the WebSocket, the dispatch
  table, reconnect, and frame routing.
- `page.js` — the page-side core (extract, click, type, select, …),
  injected into every frame; fixture-tested by `page_test.go`.
- `guard.js` — the sensitive-input field check (password / autocomplete /
  label / visible question text), injected before `page.js`; it never reads a
  field's value. A protected path: see docs/browser.md "Sensitive-input guard".
- `frames.js` — pure helpers that number elements tab-wide across
  frames and route an index back to its frame.
- `popup.html` / `popup.js` — Connect / Disconnect UI, the Shape button
  and the call log.
- `icons/shape.svg` — the icon's source: the Shape (Flow) mark, white on
  #6D4AFF. `icons/icon-{16,32,48,128}.png` are rendered from it by a
  small rasterizer in `icons_test.go`, which also fails when they drift:

      go test ./pkg/browser/live -run TestExtensionIconsRenderShapeSVG -update-icons

  The SVG is a developer file and is left out of the store zip.
- `stitch_test.cjs` / `shape_test.cjs` — behavioral fixtures that load the
  real scripts into a Node sandbox (`node --test <file>`; no browser).

## Security model

- Loopback only. The extension never connects to anything other than
  `127.0.0.1`.
- All page automation runs in your real Chrome session. **Treat what
  the agent sees as confidential** — never use this mode for prompts
  that may exfiltrate page contents to a third party without your
  consent.
