// ycode-live extension — service worker
//
// Maintains a WebSocket to the ycode Go-side hub (default
// 127.0.0.1:58082/ws). Each incoming request is dispatched to a
// chrome.* API or a content-script injection; the result is shipped
// back over the same socket. A chrome.alarms ping every 25 seconds
// keeps the MV3 service worker from being killed mid-session.

importScripts("frames.js"); // frameOrder, locateIndex, totalCount, mergeExtract

// Each browser gets its own hub port so several stay connected at once:
// 58081 + (first letter - 'b') — brave 58081, chrome 58082, edge 58084.
const UA = (self.navigator && navigator.userAgent) || "";
const DEFAULT_PORT = /\bEdg\//.test(UA) ? 58084 : (self.navigator && navigator.brave) ? 58081 : 58082;
const RECONNECT_BASE_MS = 1000;
const RECONNECT_MAX_MS = 15000;
const KEEPALIVE_PERIOD_MIN = 25 / 60; // 25 seconds, expressed in minutes

let ws = null;
let reconnectMs = RECONNECT_BASE_MS;
let connectedPort = 0;
// One hub serves every browser and every profile: each copy of the extension
// dials /mux on MAIN_PORT and says who it is in its _hello (a random id kept
// per installed copy, and the browser's name); the hub keeps them apart and
// tells this copy its profile number. A hub that predates /mux refuses that
// path, and the copy falls back to /ws on this browser's own port
// (DEFAULT_PORT), where one profile connects at a time.
const MAIN_PORT = 58082;
let userPort = 0; // a port the user typed; 0: MAIN_PORT, then DEFAULT_PORT
// WORKER_VERSION is this file's own version, equal to the manifest's. Chrome
// can keep running an older cached worker beside newer files; the popup
// compares the two and reloads the extension when they differ.
const WORKER_VERSION = "0.16.1";
let tryLegacy = false; // the next dial is /ws: the hub last dialed has no /mux
let hubProfile = 0; // this profile's number at the hub (bashy browser --profile N)
let activeTabId = null;
// User intent. Only the popup's connect/disconnect commands flip this.
// openWS/scheduleReconnect bail when it's false so a disconnect (or a
// socket that closes after the user asked to stop) fully tears down the
// reconnect loop instead of spinning on ERR_CONNECTION_REFUSED forever.
let wantConnected = false;
let reconnectTimer = null;
// Set by the popup's Connect: the next dial asks the hub to take over from
// another profile. Automatic reconnects never take over (todo 105a358a).
let takeoverNext = false;
// The hub's last refusal (4409: another profile holds it; 4410: another
// profile took over), shown in the popup; cleared on Connect.
let hubBusy = "";
const CLOSE_HUB_BUSY = 4409;
const CLOSE_TAKEN_OVER = 4410;
const CLOSE_HUB_PAUSED = 4423; // the user turned the hub off (tray or `bashy browser hub pause`)

// Toolbar badge: whether bashy can reach this browser, at a glance.
// connected: none · paused: OFF (grey) · another profile holds the hub: …
// (amber) · hub/outpost unreachable: ! (red) · not connecting: none.
const BADGES = {
  connected: ["", null, "connected to bashy"],
  idle: ["", null, "not connected — click Connect this tab"],
  paused: ["OFF", "#6B7280", "the browser hub is off — turn it on from the tray or run: bashy browser hub resume"],
  busy: ["…", "#D97706", "another browser profile is using the bashy hub — Connect here to take over"],
  down: ["!", "#DC2626", "cannot reach the bashy hub (is outpost or `bashy browser hub` running?)"],
};
function setBadge(state) {
  const [text, color, why] = BADGES[state] || BADGES.idle;
  try {
    chrome.action.setBadgeText({ text });
    if (color) chrome.action.setBadgeBackgroundColor({ color });
    chrome.action.setTitle({ title: "bashy live — " + why });
  } catch (e) { /* action API unavailable: badge is cosmetic */ }
}

// --- route: which tab an agent drives, and which chat answers for it ---
//
// A successful call that names {agent, chat} binds the tab it acted on to
// that agent and that exact Bashy chat id. Routes are keyed by exact tab id
// and live only as long as THIS socket and that tab, so one agent can drive
// several tabs and each keeps its own banner. A socket close, Disconnect, or
// the tab closing clears them. Memory only: a restarted worker simply has no
// route until the next call. The ONE thing persisted is the set of tab ids
// that carry a banner (chrome.storage.session, ids only: no chat, agent or
// route), so a restarted worker can remove the banners it orphaned. It never
// restores a route: authority belongs to the current live socket.
const BANNER_KEY = "liveBannerTabs";
const bannerTabs = new Set(); // tab ids this worker marked
const shapeTabs = new Map(); // nonce -> the tab a press came from
const routes = new Map(); // tabId -> {tabId, agent, chat, stale}

// paintBanner runs inside the page. It adds one small, click-through label
// (no focus, no listeners) and never touches the page's own elements.
function paintBanner(label, color) {
  const ID = "__bashy_live_banner__";
  const old = document.getElementById(ID);
  if (old) old.remove();
  if (!label) return;
  const el = document.createElement("div");
  el.id = ID;
  el.textContent = "Bashy \u00b7 " + label;
  el.setAttribute("style", "position:fixed;top:6px;right:6px;z-index:2147483647;pointer-events:none;" +
    "background:" + (/^#[0-9a-f]{6}$/i.test(color || "") ? color : "#6d28d9") + ";color:#fff;font:600 11px/1.4 system-ui,sans-serif;padding:2px 8px;" +
    "border-radius:10px;opacity:.92;max-width:40vw;overflow:hidden;text-overflow:ellipsis;white-space:nowrap");
  (document.body || document.documentElement).appendChild(el);
}

async function paintTab(tabId, label, color) {
  try {
    await chrome.scripting.executeScript({ target: { tabId }, func: paintBanner, args: [label, color || null] });
  } catch (_) { /* a page that cannot be scripted (chrome://, a closed tab) has no banner */ }
}

// One stable colour per agent name (FNV-1a over the name), shared by the
// in-page banner and the popup row so the two can be matched by eye. Every
// entry is dark enough for white text.
const AGENT_COLORS = ["#6d28d9", "#0369a1", "#b45309", "#be123c", "#047857", "#a21caf",
  "#1d4ed8", "#c2410c", "#0f766e", "#4d7c0f", "#9f1239", "#475569"];
function agentColor(agent) {
  let h = 2166136261;
  for (let i = 0; i < agent.length; i++) h = Math.imul(h ^ agent.charCodeAt(i), 16777619) >>> 0;
  return AGENT_COLORS[h % AGENT_COLORS.length];
}

function routeLabel(r) {
  return r.agent + (r.stale ? " (chat gone)" : "");
}

// Writes to session storage are serialized: each one stores the set as it is
// WHEN it runs, so a slow older write can never overwrite a newer one.
let persistChain = Promise.resolve();
function persistBanners() {
  persistChain = persistChain.then(async () => {
    try {
      await chrome.storage.session.set({ [BANNER_KEY]: [...bannerTabs] });
    } catch (_) { /* session storage unavailable: orphans are not swept */ }
  });
  return persistChain;
}

// removeBanner takes the banner off one tab and only THEN forgets its id, so a
// worker that dies mid-removal still finds the id stored. A tab that was bound
// again meanwhile keeps its id (and banner).
async function removeBanner(id) {
  if (routes.has(id)) return;
  await paintTab(id, null);
  if (!routes.has(id)) bannerTabs.delete(id);
  await persistBanners();
}

// sweepOrphanBanners runs once at worker start: every id a previous worker
// marked is kept (stored again) until its banner removal has been attempted.
// Tabs with a live route are skipped.
async function sweepOrphanBanners() {
  let ids = [];
  try {
    await persistChain;
    const got = await chrome.storage.session.get(BANNER_KEY);
    if (got && Array.isArray(got[BANNER_KEY])) ids = got[BANNER_KEY].filter(Number.isInteger);
  } catch (_) { return; }
  for (const id of ids) bannerTabs.add(id);
  await persistBanners();
  for (const id of ids) await removeBanner(id);
}

async function bindRoute(tabId, agent, chat) {
  if (!Number.isInteger(tabId) || typeof agent !== "string" || typeof chat !== "string" || !agent || !chat) return;
  const r = { tabId, agent: agent.slice(0, 64), chat: chat.slice(0, 128), stale: false };
  r.color = agentColor(r.agent);
  routes.set(tabId, r);
  bannerTabs.add(tabId);
  await persistBanners(); // the id is stored BEFORE the banner can exist
  if (routes.get(tabId) === r) await paintTab(tabId, routeLabel(r), r.color);
}

function clearRoutes() {
  routes.clear();
  const marked = [...bannerTabs];
  // Ids stay stored until each removal attempt completes.
  return Promise.all(marked.map(removeBanner));
}
sweepOrphanBanners();

chrome.tabs.onRemoved.addListener((tabId) => {
  routes.delete(tabId); // the page is gone with its banner
  if (bannerTabs.delete(tabId)) persistBanners();
});
// A navigation replaces the document, and the banner with it.
chrome.tabs.onUpdated.addListener((tabId, info, tab) => {
  const r = routes.get(tabId);
  if (r && info && info.status === "complete") paintTab(tabId, routeLabel(r), r.color);
  // One completed navigation, never tab title updates or private windows.
  // Visits have no remote fallback, offline buffer or Shape recipient.
  if (!tab || tab.incognito || info?.status !== "complete" ||
      !wantConnected || !ws || ws.readyState !== WebSocket.OPEN) return;
  try {
    const hub = new URL(ws.url);
    if (hub.protocol !== "ws:" || hub.hostname !== "127.0.0.1") return;
    const page = new URL(tab.url);
    if (!["https:", "http:"].includes(page.protocol)) return;
    const address = page.origin + page.pathname;
    if (address.length > 4096) return;
    const title = (tab.title || "").slice(0, 1024);
    ws.send(JSON.stringify({ id: 0, method: "_visit", result: { address, title } }));
  } catch { /* no page or local socket */ }
});

// --- entry: open/close commands from popup ---

chrome.runtime.onMessage.addListener((msg, _sender, sendResponse) => {
  if (msg && msg.type === "ycode-live:connect") {
    userPort = msg.port || 0; // 0: the user typed no port
    connectedPort = userPort || MAIN_PORT;
    tryLegacy = false;
    if (msg.tabId) {
      activeTabId = msg.tabId;
    }
    wantConnected = true;
    reconnectMs = RECONNECT_BASE_MS;
    takeoverNext = true;
    hubBusy = "";
    rememberIntent();
    if (ws && ws.readyState !== WebSocket.CLOSED) {
      try { ws.close(); } catch (e) { /* ignore */ }
      ws = null;
    }
    openWS();
    sendResponse({ status: "connecting", port: connectedPort });
  } else if (msg && msg.type === "ycode-live:disconnect") {
    // Flip intent off *before* closing so the socket's onclose handler
    // doesn't schedule a fresh reconnect.
    wantConnected = false;
    rememberIntent();
    chrome.alarms.clear("ycode-live-reconnect");
    if (reconnectTimer !== null) {
      clearTimeout(reconnectTimer);
      reconnectTimer = null;
    }
    if (ws) {
      try { ws.close(); } catch (e) { /* ignore */ }
      ws = null;
    }
    chrome.alarms.clear("ycode-live-keepalive");
    clearRoutes();
    setBadge("idle");
    sendResponse({ status: "disconnected" });
  } else if (msg && msg.type === "ycode-live:status") {
    sendResponse({
      connected: ws !== null && ws.readyState === WebSocket.OPEN,
      busy: hubBusy,
      port: connectedPort,
      profile: hubProfile,
      browser: shapeBrowser(),
      worker: WORKER_VERSION,
      tabId: activeTabId,
      routes: [...routes.values()].map((r) => ({ ...r })),
    });
  } else if (msg && msg.type === "ycode-live:shape") {
    sendShape(msg).then(sendResponse);
  } else if (msg && msg.type === "ycode-live:shape-handoff") {
    sendShapeHandoff(msg).then(sendResponse);
  } else if (msg && msg.type === "ycode-live:open-assistant") {
    openAssistant(msg).then(sendResponse);
  } else if (msg && msg.type === "ycode-live:focus") {
    focusRoute(msg.tabId).then(sendResponse);
  }
  return true;
});

// --- Shape: the human sends the current tab, with a note, to an agent ---
//
// The popup's Shape button is the one frame the extension originates: the
// hub's calls are requests it answers, this is a press it reports. It goes
// as {id:0, method:"shape", result:{…}} and the hub answers with a
// `_shape_result` frame carrying the same nonce. A hub older than the
// button ignores the frame, so no answer within SHAPE_TIMEOUT_MS is
// reported as that. The note is the human's text: it is sent as a JSON
// string and never interpreted here.
const SHAPE_TIMEOUT_MS = 30000;
const shapeWaiting = new Map(); // nonce -> finish(result)
let shapeSeq = 0;

function shapeBrowser() {
  if (/\bEdg\//.test(UA)) return "edge";
  if (self.navigator && navigator.brave) return "brave";
  return "chrome";
}

// focusRoute brings the driven tab forward. It runs only on the popup's
// explicit Focus press; driving a tab never moves the human's focus.
async function focusRoute(tabId) {
  const r = routes.get(tabId);
  if (!r) return { ok: false, error: "no tab is driven by an agent" };
  try {
    const tab = await chrome.tabs.update(r.tabId, { active: true });
    if (tab && typeof tab.windowId === "number") await chrome.windows.update(tab.windowId, { focused: true });
    return { ok: true };
  } catch (e) {
    return { ok: false, error: "the driven tab is gone" };
  }
}

function sendShape(msg) {
  return new Promise((resolve) => {
    const tab = msg.tab || {};
    if (typeof tab.id !== "number") {
      resolve({ ok: false, error: "no current tab to send" });
      return;
    }
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      resolve({ ok: false, error: "not connected to the bashy hub: press Connect this tab first" });
      return;
    }
    // A press routed to the bound chat is honoured only for the bound tab on
    // this socket; the worker, not the popup, is the authority on that.
    let chat = "";
    if (msg.useRoute) {
      const r = routes.get(tab.id);
      if (!r || r.stale) {
        resolve({ ok: false, error: "this tab is no longer driven by an agent chat: type a recipient" });
        return;
      }
      chat = r.chat;
    }
    const nonce = Date.now().toString(36) + "-" + (++shapeSeq);
    const timer = setTimeout(() => {
      shapeWaiting.delete(nonce);
      shapeTabs.delete(nonce);
      resolve({ ok: false, error: "the bashy hub did not answer: it may be older than the Shape button (update bashy)" });
    }, SHAPE_TIMEOUT_MS);
    shapeTabs.set(nonce, tab.id);
    shapeWaiting.set(nonce, (res) => {
      clearTimeout(timer);
      shapeTabs.delete(nonce);
      shapeWaiting.delete(nonce);
      resolve(res);
    });
    try {
      ws.send(JSON.stringify({
        id: 0,
        method: "shape",
        result: {
          nonce,
          tab_id: tab.id,
          url: String(tab.url || ""),
          title: String(tab.title || ""),
          note: String(msg.note || ""),
          to: String(msg.to || ""),
          ...(msg.who ? { who: String(msg.who) } : {}),
          browser: shapeBrowser(),
          ...(chat ? { chat } : {}),
        },
      }));
    } catch (e) {
      shapeWaiting.get(nonce)({ ok: false, error: "could not reach the bashy hub: " + String(e.message || e) });
    }
  });
}

// The picker: who may shape this, the human's own requests, and their
// decision on a candidate. One `shape_handoff` frame, one `_shape_handoff`
// answer with the same nonce; a hub older than the picker never answers,
// and the popup then simply shows no list.
const HANDOFF_TIMEOUT_MS = 8000;

function sendShapeHandoff(msg) {
  return new Promise((resolve) => {
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      resolve({ ok: false, error: "not connected to the bashy hub" });
      return;
    }
    const nonce = "h-" + Date.now().toString(36) + "-" + (++shapeSeq);
    const timer = setTimeout(() => {
      shapeWaiting.delete(nonce);
      resolve({ ok: false, error: "the bashy hub did not answer" });
    }, HANDOFF_TIMEOUT_MS);
    shapeWaiting.set(nonce, (res) => {
      clearTimeout(timer);
      shapeWaiting.delete(nonce);
      resolve(res);
    });
    try {
      ws.send(JSON.stringify({
        id: 0,
        method: "shape_handoff",
        result: { nonce, op: String(msg.op || "agents"), ...(msg.id ? { id: String(msg.id) } : {}) },
      }));
    } catch (e) {
      shapeWaiting.get(nonce)({ ok: false, error: "could not reach the bashy hub: " + String(e.message || e) });
    }
  });
}

// onShapeHandoff passes the hub's answer through: it is the hub's data.
function onShapeHandoff(params) {
  const finish = params && shapeWaiting.get(params.nonce);
  if (finish) finish({ ...params, ok: params.ok === true });
}

// onShapeResult settles the press a `_shape_result` frame answers.
function onShapeResult(params) {
  const finish = params && shapeWaiting.get(params.nonce);
  if (!finish) return;
  const stale = params.stale === true;
  const r = stale ? routes.get(shapeTabs.get(params.nonce)) : null;
  if (r) {
    r.stale = true;
    paintTab(r.tabId, routeLabel(r), r.color);
  }
  finish({
    ok: params.ok === true,
    status: String(params.status || ""),
    error: String(params.error || ""),
    truncated: params.truncated === true,
    ...(stale ? { stale: true } : {}),
  });
}

// --- remembered intent: zero-touch reconnect ---
//
// The extension connects when it is installed and stays that way
// (remembered in chrome.storage.local) until the user presses Disconnect. A Chrome restart, a service-worker restart, a hub
// restart, or a hub-requested reload then reconnects by itself: the
// worker re-reads the intent at startup, and a periodic alarm (which,
// unlike setTimeout, wakes a suspended MV3 worker) retries while the
// hub is down. Loopback only; nothing new is reachable.

function rememberIntent() {
  try {
    chrome.storage.local.set({ liveIntent: { want: wantConnected, port: userPort, tabId: activeTabId } });
  } catch (_) { /* storage unavailable: intent lasts for this worker only */ }
}

async function restoreIntent() {
  try {
    // No remembered intent at all means a fresh install: connect by itself
    // (owner, 2026-12-06: installing is the whole setup). A Disconnect is
    // remembered as want:false and is respected.
    const liveIntent = (await chrome.storage.local.get("liveIntent")).liveIntent || { want: true };
    if (!liveIntent.want || wantConnected) return;
    wantConnected = true;
    // A port the user never chose follows this browser's default (an Edge
    // copy that remembered the old shared 58082 moves to 58084).
    const { portSetByUser } = await chrome.storage.local.get("portSetByUser");
    userPort = (portSetByUser && liveIntent.port) || 0;
    connectedPort = userPort || MAIN_PORT;
    if (liveIntent.tabId) activeTabId = liveIntent.tabId; // stale ids fall back in targetTab()
    reconnectMs = RECONNECT_BASE_MS;
    openWS();
  } catch (_) { /* nothing remembered */ }
}

chrome.runtime.onStartup.addListener(restoreIntent);
chrome.runtime.onInstalled.addListener(restoreIntent);
restoreIntent();

// --- websocket lifecycle ---

function openWS() {
  if (!wantConnected) {
    return;
  }
  if (ws && ws.readyState !== WebSocket.CLOSED) {
    return;
  }
  // /mux first; /ws on this browser's own port when the hub has no /mux.
  const viaMux = !tryLegacy;
  const port = userPort || (viaMux ? MAIN_PORT : DEFAULT_PORT);
  connectedPort = port;
  let url = `ws://127.0.0.1:${port}/mux`;
  if (!viaMux) {
    url = `ws://127.0.0.1:${port}/ws` + (takeoverNext ? "?takeover=1" : "");
    takeoverNext = false;
  }
  let opened = false;
  try {
    ws = new WebSocket(url);
  } catch (err) {
    console.warn("ycode-live: WebSocket constructor failed", err);
    setBadge("down");
    scheduleReconnect();
    return;
  }
  ws.onopen = () => {
    setBadge("connected");
    reconnectMs = RECONNECT_BASE_MS;
    opened = true;
    if (viaMux) takeoverNext = false; // /mux has nobody to take over from
    chrome.alarms.clear("ycode-live-reconnect");
    chrome.alarms.create("ycode-live-keepalive", { periodInMinutes: KEEPALIVE_PERIOD_MIN });
    // _hello envelope — id == 0, method == "_hello", result carries
    // {version, methods, permissions}. The hub uses this to detect
    // version drift without a separate round-trip.
    // install_type lets the hub tell a store install (updated by the
    // store) from an unpacked copy (hot-reloaded from the bashy folder).
    // getSelf needs no "management" permission.
    const sock = ws;
    const sendHello = async (installType) => {
      // One id per installed copy (per profile), so the hub can tell two
      // profiles on the same version apart and reload each once.
      let instance = "";
      try {
        const got = await chrome.storage.local.get("instanceId");
        instance = got.instanceId || "";
        if (!instance) {
          instance = crypto.randomUUID();
          await chrome.storage.local.set({ instanceId: instance });
        }
      } catch (e) { /* storage unavailable: per-version reload only */ }
      try {
        const manifest = chrome.runtime.getManifest();
        sock.send(JSON.stringify({
          id: 0,
          method: "_hello",
          result: {
            version: manifest.version,
            methods: SUPPORTED_METHODS,
            permissions: manifest.permissions || [],
            install_type: installType,
            instance,
            browser: shapeBrowser(),
          },
        }));
      } catch (e) {
        console.warn("ycode-live: _hello send failed", e);
      }
    };
    try {
      chrome.management.getSelf().then((self) => sendHello(self.installType || ""), () => sendHello(""));
    } catch (e) {
      sendHello("");
    }
  };
  ws.onmessage = onMessage;
  ws.onerror = (e) => console.warn("ycode-live: socket error", e);
  const sock = ws;
  ws.onclose = (ev) => {
    // An old socket closing late is inert: it must not clear the routes,
    // drain receipts, alarms or status, or schedule a reconnect for a newer one.
    if (ws !== sock) return;
    ws = null;
    hubProfile = 0;
    if (viaMux && !opened && wantConnected) {
      // No /mux there: an older hub, or none. Try /ws at once; if that
      // fails too the usual backoff follows and starts again at /mux.
      tryLegacy = true;
      openWS();
      return;
    }
    tryLegacy = false;
    clearRoutes();
    chrome.alarms.clear("ycode-live-keepalive");
    for (const finish of [...shapeWaiting.values()]) {
      finish({ ok: false, error: "the bashy hub disconnected before it answered" });
    }
    if (ev && ev.code === CLOSE_HUB_PAUSED) {
      setBadge("paused");
    } else if (ev && (ev.code === CLOSE_HUB_BUSY || ev.code === CLOSE_TAKEN_OVER)) {
      setBadge("busy");
    } else if (wantConnected) {
      setBadge("down");
    }
    if (ev && (ev.code === CLOSE_HUB_BUSY || ev.code === CLOSE_TAKEN_OVER || ev.code === CLOSE_HUB_PAUSED)) {
      // Another profile holds the hub. Keep retrying slowly so this one
      // resumes when that one leaves, without evicting it.
      hubBusy = ev.reason || "another browser profile is connected";
      reconnectMs = RECONNECT_MAX_MS;
    } else {
      hubBusy = "";
    }
    scheduleReconnect();
  };
}

function scheduleReconnect() {
  // Respect user intent — a disconnect (or a close that races the
  // disconnect command) must not revive the loop.
  if (!wantConnected) {
    return;
  }
  // Backstop that survives worker suspension (min period ~30s).
  chrome.alarms.create("ycode-live-reconnect", { periodInMinutes: 0.5 });
  if (reconnectTimer !== null) {
    return; // a reconnect is already pending
  }
  reconnectTimer = setTimeout(() => {
    reconnectTimer = null;
    openWS();
  }, reconnectMs);
  reconnectMs = Math.min(reconnectMs * 2, RECONNECT_MAX_MS);
}

chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name === "ycode-live-reconnect") {
    if (!wantConnected) restoreIntent();
    else openWS();
    return;
  }
  if (alarm.name === "ycode-live-keepalive" && ws && ws.readyState === WebSocket.OPEN) {
    // No-op send keeps the MV3 worker alive without server traffic.
    try { ws.send(JSON.stringify({ id: 0, method: "_ping" })); } catch (e) { /* ignore */ }
  }
});

// --- request dispatch ---

const SUPPORTED_METHODS = [
  "navigate", "back", "screenshot", "extract", "text",
  "click", "type", "select", "scroll", "tabs", "evaluate",
  "wait_for_selector", "keyboard_press",
  "clipboard_read", "clipboard_write",
  "cookies_get", "storage_get", "capabilities",
  "dispatch_event",
  // open_beside opens a hub-served copy sheet next to the driven tab:
  // Chrome's split view when available, otherwise the adjacent tab.
  "open_beside",
  // The sensitive-input guard (guard.js): the hub's gate preflights every
  // type with guard_field and refuses type/select/keypress when this
  // extension does not advertise it; guard_focus hands a refused field to
  // the human operator.
  "guard_field", "guard_focus",
  // guard_fill types an operator's answer the guard admitted for one field
  // (the hub refuses it without that admission); it never echoes the value.
  "guard_fill",
  // The hub asks a stale extension to reload itself after refreshing
  // its unpacked folder (zero-touch upgrade).
  "reload",
  // DevTools-flavored — gated on a long-lived chrome.debugger attach
  // managed by debuggerAttach below.
  "network_list", "console_get", "perf_start", "perf_stop", "lighthouse",
];

// --- chrome.debugger attach manager + devtools event buffers --------
//
// chrome.debugger.attach is exclusive per-target, so multiple consumers
// (trusted keystrokes; long-lived Network/Runtime/Tracing listeners)
// share one attach via reference counting. Each acquire(tabId, domain)
// must pair with release; the attach is dropped when refCount hits 0.
// onDetach (page close, user-dismissed banner, etc.) wipes the entry
// so a subsequent acquire reattaches cleanly.
//
// Ring buffers (network responses, console messages) live module-level
// and start capturing on first acquire — matches probe semantics
// ("capture begins when the agent asks").

const NET_RING_MAX = 200;
const CONSOLE_RING_MAX = 200;

let netRing = [];
let consoleRing = [];
let traceState = { active: false, startedAt: 0, eventCount: 0 };

function pushBounded(ring, entry, max) {
  ring.push(entry);
  if (ring.length > max) ring.splice(0, ring.length - max);
}

const debuggerAttach = {
  // tabId -> { refCount, domains: Set<string> }
  byTab: new Map(),

  async acquire(tabId, domain) {
    let state = this.byTab.get(tabId);
    if (!state) {
      state = { refCount: 0, domains: new Set() };
      this.byTab.set(tabId, state);
      await chrome.debugger.attach({ tabId }, "1.3");
    }
    state.refCount++;
    if (domain && !state.domains.has(domain)) {
      await chrome.debugger.sendCommand({ tabId }, `${domain}.enable`);
      state.domains.add(domain);
    }
  },

  async release(tabId) {
    const state = this.byTab.get(tabId);
    if (!state) return;
    state.refCount--;
    if (state.refCount <= 0) {
      this.byTab.delete(tabId);
      try { await chrome.debugger.detach({ tabId }); } catch (_) { /* already gone */ }
    }
  },
};

chrome.debugger.onDetach.addListener((source, reason) => {
  if (source && source.tabId) {
    debuggerAttach.byTab.delete(source.tabId);
  }
  // Trace state belongs to whichever tab was being recorded; just
  // mark it inactive on any detach so a fresh perf_start works.
  if (traceState.active) traceState.active = false;
});

chrome.debugger.onEvent.addListener((_source, method, params) => {
  try {
    if (method === "Network.responseReceived" && params && params.response) {
      pushBounded(netRing, {
        url: params.response.url,
        status: params.response.status,
        mime_type: params.response.mimeType,
        resource_type: params.type,
        when: new Date().toISOString(),
      }, NET_RING_MAX);
    } else if (method === "Runtime.consoleAPICalled" && params) {
      const text = (params.args || []).map((a) => {
        if (a.value !== undefined) return String(a.value);
        if (a.description) return a.description;
        return "";
      }).join(" ");
      pushBounded(consoleRing, {
        level: params.type,
        text: text,
        when: new Date().toISOString(),
      }, CONSOLE_RING_MAX);
    } else if (method === "Runtime.exceptionThrown" && params && params.exceptionDetails) {
      const det = params.exceptionDetails;
      const text = (det.exception && det.exception.description) || det.text || "";
      pushBounded(consoleRing, {
        level: "exception",
        text: text,
        when: new Date().toISOString(),
      }, CONSOLE_RING_MAX);
    } else if (method === "Tracing.dataCollected" && traceState.active && params && params.value) {
      traceState.eventCount += params.value.length;
    }
  } catch (e) {
    console.warn("ycode-live: debugger event handler failed", e);
  }
});

// --- tool-call debug log ---------------------------------------------
//
// Bounded ring buffer of recent tool calls, surfaced in the popup UI
// below the connection status and optionally mirrored to console.debug
// for power users. In-memory only; service-worker eviction wipes it.

const TOOL_LOG_MAX = 50;
const PREVIEW_MAX = 240;
let toolLog = [];
let debugMirror = false;
const logPorts = new Set();

chrome.storage.local.get(["ycodeDebugMirror"], ({ ycodeDebugMirror }) => {
  debugMirror = ycodeDebugMirror === true;
});

function previewValue(v) {
  if (v === null || v === undefined) return "";
  let s;
  try {
    s = typeof v === "string" ? v : JSON.stringify(v);
  } catch (_) {
    s = String(v);
  }
  if (s.length > PREVIEW_MAX) return s.slice(0, PREVIEW_MAX) + "…";
  return s;
}

function broadcastLog(msg) {
  for (const p of logPorts) {
    try { p.postMessage(msg); } catch (_) { /* port closed */ }
  }
}

// logParams keeps typed text out of the tool log (popup panel and debug
// mirror): a type or clipboard write is logged by length only, so a value
// the guard refused page-side — or any value — is never retained here.
function logParams(method, params) {
  if ((method === "type" || method === "clipboard_write" || method === "guard_fill") && params && typeof params.text === "string") {
    return Object.assign({}, params, { text: `<${params.text.length} chars>` });
  }
  return params;
}

function recordToolCall(call) {
  call.params = logParams(call.method, call.params);
  const entry = {
    id: call.id,
    method: call.method,
    paramsPreview: previewValue(call.params),
    resultPreview: call.error ? "" : previewValue(call.result),
    error: call.error || "",
    ok: !call.error,
    durationMs: call.durationMs,
    startedAt: call.startedAt,
  };
  toolLog.push(entry);
  if (toolLog.length > TOOL_LOG_MAX) {
    toolLog.splice(0, toolLog.length - TOOL_LOG_MAX);
  }
  if (debugMirror) {
    const tag = entry.ok ? "ok" : "err";
    console.debug(
      `ycode-live[${tag}] ${entry.method} ${entry.durationMs}ms`,
      { params: call.params, result: call.result, error: entry.error },
    );
  }
  broadcastLog({ kind: "entry", entry });
}

chrome.runtime.onConnect.addListener((port) => {
  if (port.name !== "ycode-live:log-stream") return;
  logPorts.add(port);
  try {
    port.postMessage({ kind: "snapshot", entries: toolLog, mirror: debugMirror });
  } catch (_) { /* popup already closed */ }
  port.onMessage.addListener((msg) => {
    if (!msg) return;
    if (msg.type === "clear") {
      toolLog = [];
      broadcastLog({ kind: "snapshot", entries: toolLog, mirror: debugMirror });
    } else if (msg.type === "mirror") {
      debugMirror = !!msg.value;
      chrome.storage.local.set({ ycodeDebugMirror: debugMirror });
      broadcastLog({ kind: "mirror", mirror: debugMirror });
    }
  });
  port.onDisconnect.addListener(() => logPorts.delete(port));
});

async function onMessage(ev) {
  let req;
  try {
    req = JSON.parse(ev.data);
  } catch (e) {
    return; // not our protocol
  }
  if (!req || typeof req.id !== "number") return;
  if (req.method === "_pong" || req.method === "_ping") return;
  if (req.method === "_profile") {
    hubProfile = (req.params && req.params.profile) || 0;
    return;
  }
  if (req.method === "_shape_result") {
    onShapeResult(req.params);
    return;
  }
  if (req.method === "_shape_handoff") {
    onShapeHandoff(req.params);
    return;
  }

  const startedAt = Date.now();
  let result;
  let error = "";
  try {
    result = await dispatch(req.method, req.params || {});
    ws.send(JSON.stringify({ id: req.id, result }));
  } catch (err) {
    error = String(err.message || err);
    ws.send(JSON.stringify({ id: req.id, error }));
  }
  // Record EVERY dispatched method — including capabilities. Do not
  // add per-method skips here. A pathological client that hammers
  // capabilities (or any other low-cost probe) is exactly what this
  // log is meant to surface; suppressing "noisy" methods hides the
  // misbehavior that the panel exists to catch.
  recordToolCall({
    id: req.id,
    method: req.method,
    params: req.params || {},
    result,
    error,
    durationMs: Date.now() - startedAt,
    startedAt,
  });
}

// targetTabId is the ONE source of truth for "which tab is being
// driven". Every method that touches a page resolves through it —
// including screenshot, which previously captured whatever happened to
// be in the foreground and so could hand back a real PNG of a page the
// caller never asked for.
async function targetTabId() {
  return (await targetTab()).id;
}

async function targetTab() {
  if (activeTabId !== null) {
    try {
      return await chrome.tabs.get(activeTabId);
    } catch (e) {
      activeTabId = null;
    }
  }
  const tabs = await chrome.tabs.query({ active: true, currentWindow: true });
  if (tabs.length === 0) throw new Error("no active tab");
  activeTabId = tabs[0].id;
  rememberIntent(); // a restarted worker drives the same tab
  return tabs[0];
}

// guardTabId resolves the tab a guard follow-up (guard_fill, guard_focus)
// names: the tab whose field the guard checked before it asked the
// operator. The worker may have been stopped or reloaded while the
// operator answered, losing the driven tab; the answer must still land in
// THAT tab, and never in whatever tab is active now — when it is gone, the
// call fails.
async function guardTabId(params) {
  const id = params && params.tab_id;
  if (!Number.isInteger(id) || id <= 0) return targetTabId();
  try {
    await chrome.tabs.get(id);
  } catch (_) {
    throw new Error("guard: the tab the field was checked in is gone (cause: tab-gone)");
  }
  activeTabId = id;
  rememberIntent();
  return id;
}

async function dispatch(method, params) {
  // Capabilities does not need a tab (it's a pure metadata read).
  if (method === "capabilities") return capabilities();
  if (method === "reload") {
    // Answer first, then reload; restoreIntent reconnects the new code.
    setTimeout(() => chrome.runtime.reload(), 200);
    return { content: "reloading", data: JSON.stringify({ from: chrome.runtime.getManifest().version }) };
  }
  if (method === "cookies_get") return cookiesGet(params);
  if (method === "tabs") return handleTabs(params);

  const addressed = !!(params && (params.match_url || params.match_title || params.by_id));
  let tabId;
  if (addressed) {
    // An addressed call acts on the one tab it names or fails; it never
    // falls back to the active tab.
    const tabs = await chrome.tabs.query({});
    const t = selectTab(tabs, params, null);
    const pinned = params.tab_id;
    if (!params.by_id && Number.isInteger(pinned) && pinned > 0 && pinned !== t.id) {
      throw new Error(`tabs: target changed — the address now resolves to tab ${t.id}, not tab ${pinned} (cause: tab-mismatch)`);
    }
    tabId = t.id;
    activeTabId = tabId;
    rememberIntent();
  } else if (method === "navigate") {
    // Unaddressed navigate opens a new tab instead of hijacking the active one.
    const t = await chrome.tabs.create({ url: "about:blank" });
    activeTabId = t.id;
    rememberIntent();
    tabId = t.id;
  } else {
    tabId = (method === "guard_fill" || method === "guard_focus") ? await guardTabId(params) : await targetTabId();
  }
  const out = await dispatchOnTab(method, params, tabId);
  // Bind only once the target resolved and the action succeeded.
  if (params && params.agent && params.chat) await bindRoute(tabId, params.agent, params.chat);
  // Stamp the resolved tab on every page-touching result so a caller
  // can prove which page answered instead of inferring it.
  if (out && typeof out === "object" && out.tab_id === undefined) {
    out.tab_id = tabId;
  }
  return out;
}

async function dispatchOnTab(method, params, tabId) {
  switch (method) {
    case "open_beside":
      return openBeside(tabId, params);
    case "navigate":
      return navigate(tabId, params.url);
    case "back":
      return chrome.tabs.goBack(tabId).then(() => extractInTab(tabId, {}));
    case "screenshot":
      return takeScreenshot(tabId, params);
    case "extract":
      return extractInTab(tabId, params);
    case "text":
      return textInTab(tabId, params);
    case "click":
      return clickObserved(tabId, params);
    case "type":
      return runInTab(tabId, "type", params);
    case "select":
      return runInTab(tabId, "select", params);
    case "scroll":
      return runInTab(tabId, "scroll", params);
    case "evaluate":
      return evaluateInTab(tabId, params.script);
    case "guard_field":
      return runInTab(tabId, "guardField", params);
    case "guard_focus":
      return guardFocus(tabId, params);
    case "guard_fill":
      return guardFill(tabId, params);
    case "dispatch_event":
      return dispatchEventInTab(tabId, params);
    case "wait_for_selector":
      return waitForSelector(tabId, params);
    case "keyboard_press":
      return keyboardPress(tabId, params);
    case "clipboard_read":
      return clipboardRead(tabId);
    case "clipboard_write":
      return clipboardWrite(tabId, params);
    case "storage_get":
      return storageGet(tabId, params);
    case "network_list":
      return networkList(tabId);
    case "console_get":
      return consoleGet(tabId);
    case "perf_start":
      return perfStart(tabId);
    case "perf_stop":
      return perfStop(tabId);
    case "lighthouse":
      return lighthouse(tabId);
  }
  throw new Error(
    `unknown method: ${method}; expected one of: ${SUPPORTED_METHODS.join(", ")}`
  );
}

function capabilities() {
  const m = chrome.runtime.getManifest();
  return {
    data: JSON.stringify({
      mode: "live",
      version: m.version,
      methods: SUPPORTED_METHODS,
      permissions: m.permissions || [],
    }),
  };
}

async function cookiesGet(params) {
  // Use the chrome.cookies API rather than document.cookie so HttpOnly
  // cookies are visible. Filters: name + domain (both optional).
  const tabId = await targetTabId();
  const tab = await chrome.tabs.get(tabId);
  let domain = params.domain || "";
  try {
    if (!domain && tab.url) domain = new URL(tab.url).hostname;
  } catch (_) { /* about:blank etc */ }
  const all = await chrome.cookies.getAll({});
  const want = (params.name || "").trim();
  const out = [];
  for (const c of all) {
    if (want && c.name !== want) continue;
    if (domain) {
      // chrome cookies store .example.com — match by suffix.
      const cd = (c.domain || "").replace(/^\./, "");
      if (cd !== domain && !domain.endsWith("." + cd) && !cd.endsWith("." + domain)) continue;
    }
    out.push({
      name: c.name, value: c.value, domain: c.domain, path: c.path,
      secure: c.secure, httpOnly: c.httpOnly,
      session: c.session, sameSite: c.sameSite,
      expirationDate: c.expirationDate,
    });
  }
  return { data: JSON.stringify(out) };
}

async function navigate(tabId, url) {
  if (!url) throw new Error("navigate: url required");
  await chrome.tabs.update(tabId, { url });
  await waitForLoad(tabId);
  return extractInTab(tabId, {});
}

function waitForLoad(tabId) {
  return new Promise((resolve) => {
    const listener = (updatedId, info) => {
      if (updatedId === tabId && info.status === "complete") {
        chrome.tabs.onUpdated.removeListener(listener);
        resolve();
      }
    };
    chrome.tabs.onUpdated.addListener(listener);
    setTimeout(() => {
      chrome.tabs.onUpdated.removeListener(listener);
      resolve();
    }, 20000);
  });
}

const SETTLE_MS_DEFAULT = 150;

// CDP_CAPTURE_TIMEOUT_MS bounds the debugger capture path.
//
// A background tab has no compositing surface, and Page.captureScreenshot on
// one does not fail — it NEVER RETURNS. That is worse than an error here,
// because the focus-and-restore fallback below is reached only by a thrown
// exception, so a hang bypassed the fallback entirely and blocked until the
// caller's 30s ceiling killed the whole request. Found on the first live-mode
// run against a real background tab; no unit test over the extension source
// could have seen it.
const CDP_CAPTURE_TIMEOUT_MS = 4000;

// SETTLE_TIMEOUT_MS bounds the paint barrier. Belt and braces on top of the
// visible-tab check above: a barrier that cannot complete must cost a slightly
// early frame, never the whole request.
const SETTLE_TIMEOUT_MS = 2000;

// STITCH_TIMEOUT_MS bounds a stitched full-page capture: tiles ×
// (position + capture round trips). The hub's call ceiling is 30 s;
// the stitch must fail before it so the error — with positions already
// restored by the stitch's own finally — reaches the caller.
const STITCH_TIMEOUT_MS = 20000;

// stitchTimeoutMs is the stitch budget (the hub's call ceiling is 30 s).
// Tests override it per-load through globalThis.__bashyStitchTimeoutMs so
// the timeout path is exercisable without waiting out the production
// budget; production never sets that global.
function stitchTimeoutMs() {
  try {
    const v = globalThis.__bashyStitchTimeoutMs;
    if (typeof v === "number" && v > 0) return v;
  } catch (_) { /* no global: production budget */ }
  return STITCH_TIMEOUT_MS;
}

// STITCH_MAX_TILES caps a stitched capture (scale probe included), the
// live mirror of the CDP stitcher's cap in
// pkg/browser/internal/cdpactions/fullpage.go.
const STITCH_MAX_TILES = 48;

// STITCH_RESTORE_MS bounds the stitch's own cleanup: the layout hides
// fixed elements, so the restore in the stitch's finally must settle even
// when the operation already timed out. Best-effort past the bound —
// never an unbounded wait on the way out.
const STITCH_RESTORE_MS = 5000;

// STITCH_FOLLOW_MS is what a page gets, up to STITCH_FOLLOW_TRIES times, to
// react to a scroll before its tile is taken. Paced here, not in the page:
// Chrome slows a hidden page's timers down to one a second. A page that never
// comes to rest in that time (an endless animation) is captured as it is, with
// a note, and gets only STITCH_FOLLOW_BUSY tries for each further tile.
const STITCH_FOLLOW_MS = 100;
const STITCH_FOLLOW_TRIES = 12;
const STITCH_FOLLOW_BUSY = 4;
const STITCH_CHANGING_NOTE = "the page kept changing during the capture, so rows in the picture may be incomplete";

// CAPTURE_MAX_PX is the tallest image one capture holds; past it Chrome
// repeats the page from its top.
const CAPTURE_MAX_PX = 16384;
const FULL_PAGE_TRIES = 3;
// FULL_PAGE_STEADY_MS is added to a full-page capture's bound, for steadyWindow.
const FULL_PAGE_STEADY_MS = 8000;

function pauseMs(ms) {
  return new Promise((res) => setTimeout(res, ms));
}

function retryable(msg) {
  const e = new Error(msg);
  e.retry = true;
  return e;
}

// windowSize is the tab's real size, which no metrics override changes.
async function windowSize(tabId) {
  const tab = await chrome.tabs.get(tabId);
  return `${tab.width}x${tab.height}`;
}

// steadyWindow waits until the tab kept its size for 300 ms, and answers it.
// Attaching the debugger slides in Chrome's "started debugging this browser"
// bar, which resizes the page; a full-page capture running meanwhile comes
// back as copies of the first viewport, with no error.
async function steadyWindow(tabId) {
  const start = Date.now();
  let size = await windowSize(tabId), since = start;
  while (Date.now() - since < 300 && Date.now() - start < 2000) {
    await pauseMs(50);
    const now = await windowSize(tabId);
    if (now !== size) { size = now; since = Date.now(); }
  }
  return size;
}

// newStitchCancel makes the token takeScreenshot hands stitchFullPage:
// { cancelled } plus a promise that fires when it does, so a stitch
// stuck awaiting a chrome RPC that never settles can be released instead
// of hanging the caller past the timeout.
function newStitchCancel() {
  const cancel = { cancelled: false, fired: null, fire: null };
  cancel.fired = new Promise((resolve) => { cancel.fire = resolve; });
  return cancel;
}

function cancelStitch(cancel) {
  if (cancel && !cancel.cancelled) {
    cancel.cancelled = true;
    try { cancel.fire(); } catch (_) { /* no waiter */ }
  }
}

// vsCancel races a hanging chrome RPC against the stitch cancel. When the
// timeout already fired, the race rejects instead of awaiting a promise
// that may never settle — and because every scroll/capture mutation in
// the stitch awaits through here first, no further mutation is issued
// after a cancel. Restoration is NOT raced through here (a cancelled
// stitch still needs its page back); the finally time-boxes it instead.
function vsCancel(p, cancel) {
  if (!cancel || !cancel.fired) return p;
  if (cancel.cancelled) return Promise.reject(new Error("screenshot: stitched capture cancelled"));
  return Promise.race([p, cancel.fired.then(() => {
    throw new Error("screenshot: stitched capture cancelled");
  })]);
}

// withTimeout rejects if p has not settled within ms. The underlying promise
// is left to finish on its own — it cannot be cancelled — so callers that hold
// a resource must release it on the timeout path too.
function withTimeout(p, ms, label) {
  let timer;
  const bell = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error(label + ": no answer within " + ms + "ms")), ms);
  });
  return Promise.race([p, bell]).finally(() => clearTimeout(timer));
}

// viewportOf reads the target page's own dimensions. chrome.scripting works on
// a hidden tab even though compositing does not, which is what makes the
// surface override below possible.
async function viewportOf(tabId) {
  try {
    const [{ result } = {}] = await chrome.scripting.executeScript({
      target: { tabId },
      func: () => ({
        width: document.documentElement.clientWidth || window.innerWidth || 0,
        height: document.documentElement.clientHeight || window.innerHeight || 0,
        dpr: window.devicePixelRatio || 1,
      }),
    });
    return result || null;
  } catch (_) {
    return null;
  }
}

// settleTab waits for the renderer to actually paint the current DOM.
// Two composited frames plus a short tail: a capture issued straight
// after a click otherwise returns the PRE-click frame while `extract`
// already reports the post-click DOM — an image and a DOM that
// disagree, both reported as success.
//
// ONLY MEANINGFUL FOR A VISIBLE TAB, and getting that wrong hung the whole
// call. requestAnimationFrame NEVER FIRES in a hidden tab — Chrome stops
// servicing frames for one — so awaiting a frame there waits forever. It is
// not merely slow, it never completes, and because the await is on the path
// BEFORE the capture it took the request down with it. Measured directly:
// script injection into a hidden tab returns in 0s, while a rAF callback in
// the same tab had not fired after 2s.
//
// A hidden tab also has nothing to settle: it is not painting, and its
// capture path renders on demand. So the barrier is skipped rather than
// bounded-and-waited.
async function settleTab(tabId, settleMs, visible) {
  const ms = settleMs === undefined || settleMs === null || settleMs < 0
    ? SETTLE_MS_DEFAULT
    : settleMs;
  if (!visible) {
    // Still yield briefly so a DOM mutation issued moments ago has landed,
    // but through a timer, which a hidden tab does service.
    if (ms > 0) await new Promise((r) => setTimeout(r, Math.min(ms, 250)));
    return;
  }
  try {
    await withTimeout(chrome.scripting.executeScript({
      target: { tabId },
      args: [ms],
      func: async (ms) => {
        const frame = () => new Promise((r) => requestAnimationFrame(() => r()));
        await frame();
        await frame();
        if (ms > 0) await new Promise((r) => setTimeout(r, ms));
        return true;
      },
    }), SETTLE_TIMEOUT_MS, "settle");
  } catch (_) {
    // A page we cannot inject into (chrome://, the web store), or a frame
    // that never arrived: capture anyway, just without the barrier. Never
    // hang on the way to a screenshot.
    if (ms > 0) await new Promise((r) => setTimeout(r, ms));
  }
}

// takeScreenshot captures THE TARGET TAB — the tab every other method
// drives — not whatever is in the foreground.
//
// chrome.tabs.captureVisibleTab captures a *window's visible tab*, so
// on any window whose foreground tab is not the driven one it returns
// a real, well-formed PNG of the wrong page. The fix is to route a
// non-foreground (or full-page) capture through CDP
// Page.captureScreenshot, which addresses the tab directly, and to
// re-check the foreground tab immediately before the cheap path so the
// two can never disagree.
async function takeScreenshot(tabId, params) {
  params = params || {};
  const tab = await chrome.tabs.get(tabId);

  // Resolve visibility FIRST: it selects both the capture path and the kind
  // of settle that is even possible. Settling before knowing was the bug.
  const fullPage = !!params.full_page;
  let visible = false;
  if (!fullPage) {
    try {
      const [front] = await chrome.tabs.query({ active: true, windowId: tab.windowId });
      visible = !!front && front.id === tabId;
    } catch (_) { visible = false; }
  }

  await settleTab(tabId, params.settle_ms, visible);

  if (visible) {
    const dataUrl = await chrome.tabs.captureVisibleTab(tab.windowId, { format: "png" });
    return screenshotResult(dataUrl, tab, "capture_visible_tab", fullPage);
  }

  // Background tab, or a full-page request: CDP addresses the tab
  // itself. Costs a debugger attach (and its banner) — which is why
  // the foreground case above stays on the cheap path.
  //
  // TIME-BOUNDED: see CDP_CAPTURE_TIMEOUT_MS. A hidden tab can leave
  // Page.captureScreenshot pending forever, and an unbounded await here would
  // never reach the fallback below.
  // A failed stitch is an explicit error below: without panels the
  // stitch reports null (the single capture below is exact, no downgrade),
  // but once panels exist a beyond-viewport fallback is MISSING rows below
  // each panel's fold — reporting it as a clean full-page success would be
  // a silent downgrade. Completeness is equally unproven when the layout
  // itself failed, so that path refuses the fallback too.
  if (fullPage) {
    // Inner scroll areas show only their visible slice in a
    // beyond-viewport capture: stitch them tile by tile (positions
    // restored even on failure — the stitch's own finally). Without
    // panels the stitch reports null and the single capture below is
    // exact.
    //
    // TIME-BOUNDED WITH CANCELLATION: withTimeout only stops WAITING —
    // the stitch promise keeps scrolling and capturing after the race is
    // lost, and its tiles would race whatever runs next. So a timeout (or
    // any stitch error) first cancels the stitch, then AWAITS it: every
    // scroll/capture RPC in the stitch races the cancel, so the cancelled
    // stitch issues no further mutations and its finally restores the
    // page before this frame throws. Never return while the stitch still
    // moves.
    const cancel = newStitchCancel();
    const stitchP = stitchFullPage(tabId, cancel);
    try {
      const stitched = await withTimeout(stitchP, stitchTimeoutMs(), "stitched capture");
      if (stitched) {
        return screenshotResult(stitched.image, tab, "stitched_full_page", true, stitched.meta);
      }
    } catch (e) {
      cancelStitch(cancel);
      try { await stitchP; } catch (_) { /* restoration already ran in the stitch's finally */ }
      console.warn("ycode-live: stitched capture failed", e);
      const why = String((e && e.message) || e);
      const panels = (e && e.panels) || 0;
      throw new Error(
        `screenshot: full_page stitch failed (${why}); refusing the single-capture fallback` +
        (panels > 0 ? ` — ${panels} inner panel(s) would lose rows below the fold` : " — completeness unproven"),
      );
    }
  }
  try {
    const dataUrl = await withTimeout(
      captureViaDebugger(tabId, fullPage), CDP_CAPTURE_TIMEOUT_MS + (fullPage ? FULL_PAGE_STEADY_MS : 0), "cdp capture");
    return screenshotResult(dataUrl, tab, "cdp_capture_screenshot", fullPage);
  } catch (cdpErr) {
    // The raced promise may still be in flight holding the attach; drop our
    // reference so a timed-out capture cannot leak a debugger session.
    try { await debuggerAttach.release(tabId); } catch (_) { /* already gone */ }
    if (fullPage) {
      throw new Error(
        `screenshot: full_page needs CDP and its capture failed: ${cdpErr.message || cdpErr}`
      );
    }
    // Last resort: bring the target tab forward, capture, put the
    // previous foreground tab back. Visible to the user, so it is the
    // fallback rather than the default — but a correct image of the
    // right page beats a silent image of the wrong one.
    const [prev] = await chrome.tabs.query({ active: true, windowId: tab.windowId });
    await chrome.tabs.update(tabId, { active: true });
    try {
      await settleTab(tabId, params.settle_ms, true);
      const dataUrl = await chrome.tabs.captureVisibleTab(tab.windowId, { format: "png" });
      return screenshotResult(dataUrl, tab, "focus_and_capture", fullPage);
    } finally {
      if (prev && prev.id !== tabId) {
        try { await chrome.tabs.update(prev.id, { active: true }); } catch (_) { /* closed */ }
      }
    }
  }
}

async function captureViaDebugger(tabId, fullPage) {
  await debuggerAttach.acquire(tabId, "Page");
  try {
    if (!fullPage) return await captureOnce(tabId, false);
    for (let left = FULL_PAGE_TRIES; left > 0; left--) {
      const size = await steadyWindow(tabId);
      const image = await captureOnce(tabId, true);
      if (await windowSize(tabId) === size) return image;
    }
    throw new Error("the window kept changing size during the capture");
  } finally {
    await debuggerAttach.release(tabId);
  }
}

// captureOnce takes one CDP capture; the caller holds the debugger.
async function captureOnce(tabId, fullPage) {
  let overrode = false;
  try {
    // Force a compositing surface. A hidden tab has none, which is precisely
    // why Page.captureScreenshot hangs on one; explicit device metrics give
    // the renderer something to draw into so the capture can complete WITHOUT
    // stealing focus from whatever the operator is looking at.
    const vp = await viewportOf(tabId);
    if (vp && vp.width > 0 && vp.height > 0) {
      await chrome.debugger.sendCommand({ tabId }, "Emulation.setDeviceMetricsOverride", {
        width: vp.width, height: vp.height,
        deviceScaleFactor: vp.dpr || 1, mobile: false,
      });
      overrode = true;
    }
    const opts = { format: "png" };
    if (fullPage) opts.captureBeyondViewport = true;
    const res = await chrome.debugger.sendCommand({ tabId }, "Page.captureScreenshot", opts);
    if (!res || !res.data) throw new Error("Page.captureScreenshot returned no data");
    return res.data; // already bare base64, no data: prefix
  } finally {
    if (overrode) {
      // Leaving an override behind would resize the operator's page.
      try {
        await chrome.debugger.sendCommand({ tabId }, "Emulation.clearDeviceMetricsOverride");
      } catch (_) { /* tab closed, or already detached */ }
    }
  }
}

// tileBitmap decodes one viewport PNG (bare base64) into a bitmap for
// the stitcher's canvas compositing.
async function tileBitmap(b64) {
  const bin = atob(b64);
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
  return createImageBitmap(new Blob([bytes], { type: "image/png" }));
}

function base64Of(bytes) {
  let s = "";
  for (let i = 0; i < bytes.length; i += 8192) {
    s += String.fromCharCode.apply(null, bytes.subarray(i, i + 8192));
  }
  return btoa(s);
}

// stitchFullPage tiles the page and every inner scroll panel through
// their full extents and composites one PNG. It mirrors the CDP
// stitcher (pkg/browser/internal/cdpactions/fullpage.go) on the same
// page.js geometry (shotLayout/shotSet/shotRestore): layout once, tile
// each panel, tile the page skipping panel rows, paint panels over
// their expanded zones. Returns null when there is nothing to stitch
// (the caller falls back to the single beyond-viewport capture); the
// page is restored on EVERY post-layout path — the null path restores
// the layout's fixed-element hiding first, and the tiling path holds
// its debugger attach AND its restore inside one try/finally, so even
// an attach failure cannot strand the page hidden or scrolled.
//
// stitchTileEstimate counts the captures a stitch is expected to need —
// one scale probe, one tile per viewport of document, one per stride of
// panel content — so a plan the cap cannot cover fails BEFORE scrolling,
// mirroring the CDP stitcher's plan cap in fullpage.go.
function stitchTileEstimate(lay, panels) {
  let n = 2; // the scale probe plus the no-panels single row
  n += lay.docH > lay.vh ? Math.ceil(lay.docH / lay.vh) : 1;
  for (const a of panels) {
    const step = Math.min(a.p.h, lay.vh) || 1;
    n += Math.ceil(a.p.sh / step);
  }
  return n;
}

// cancel is newStitchCancel's token (see takeScreenshot): once set, no
// further scroll/capture mutations are issued — every setPos and shot
// races it first — while the finally still restores the page, so
// awaiting this promise after cancelling always lands on a restored
// page with nothing still moving it. A token without a fired promise
// (a bare { cancelled }) only gets the pre-await checks.
async function stitchFullPage(tabId, cancel) {
  for (let left = FULL_PAGE_TRIES; ; left--) {
    try {
      return await stitchOnce(tabId, cancel);
    } catch (e) {
      // The page is restored; what it loaded meanwhile, or its new size, stays.
      if (!e || !e.retry || left <= 1 || (cancel && cancel.cancelled)) throw e;
    }
  }
}

// frameHides asks every frame, those of other sites included, whether it is a
// main area that scrolls by itself; the page core in the top frame can look
// only into frames of its own site.
async function frameHides(tabId, lay, cancel) {
  let frames = [];
  try { frames = await vsCancel(callFrames(tabId, "shotFrame", {}), cancel); } catch (_) { return false; }
  return frames.some((f) => f.frameId && f.result && f.result.hides && f.result.area >= (lay.vw * lay.vh) / 4);
}

// outermostPanels drops panels that lie inside another one.
function outermostPanels(lay) {
  const listed = Array.isArray(lay.panels) ? lay.panels : [];
  return listed.map((p, i) => ({ p, i }))
    .filter((a) => !listed.some((q, j) => j !== a.i && q.x <= a.p.x && q.y <= a.p.y &&
      q.x + q.w >= a.p.x + a.p.w && q.y + q.h >= a.p.y + a.p.h &&
      (q.w * q.h > a.p.w * a.p.h || (q.w === a.p.w && q.h === a.p.h && j < a.i))));
}

async function stitchOnce(tabId, cancel) {
  const measured = await windowSize(tabId);
  // The layout hides fixed elements BEFORE answering, so even the
  // layout call itself is cancel-raced: a timeout that lands mid-layout
  // still waits out (bounded) a late answer and restores from it, rather
  // than stranding the page hidden.
  const rawLayout = callPage(tabId, "shotLayout", {}, "screenshot");
  let lay;
  try {
    lay = await vsCancel(rawLayout, cancel);
  } catch (e) {
    try { lay = await withTimeout(rawLayout, STITCH_RESTORE_MS, "late layout"); }
    catch (_) { lay = null; }
    await restoreStitch(tabId, lay);
    throw e;
  }
  if (!lay || !lay.vw || !lay.vh) {
    await restoreStitch(tabId, lay);
    return null;
  }
  let panels = outermostPanels(lay);
  const refuse = async (why) => {
    await restoreStitch(tabId, lay);
    const e = new Error(`screenshot: ${why}`);
    e.panels = panels.length;
    throw e;
  };
  let missed = lay.missed || "";
  if (!missed && await frameHides(tabId, lay, cancel)) missed = "a frame scrolls by itself";
  if (missed) await refuse(`${missed}, so its lower rows cannot be captured`);
  if (!panels.length) {
    const px = Math.round(lay.docH * (lay.dpr || 1));
    if (px > CAPTURE_MAX_PX) await refuse(`the page is ${px}px tall, over the ${CAPTURE_MAX_PX}px one capture can hold`);
    await restoreStitch(tabId, lay);
    return null;
  }
  const est = stitchTileEstimate(lay, panels);
  if (est > STITCH_MAX_TILES) {
    await restoreStitch(tabId, lay);
    const over = new Error(`screenshot: stitch needs ~${est} captures, over the ${STITCH_MAX_TILES} cap`);
    over.panels = panels.length;
    throw over;
  }
  const throwIfCancelled = () => {
    if (cancel && cancel.cancelled) throw new Error("screenshot: stitched capture cancelled");
  };
  let changing = false;
  const setPos = async (x, y, p, pt) => {
    const ask = async (fn, arg) => {
      throwIfCancelled();
      const r = await vsCancel(callPage(tabId, fn, arg, "screenshot"), cancel);
      if (r.error) throw r.retry ? retryable(`screenshot: ${r.error}`) : new Error(`screenshot: ${r.error}`);
      return r;
    };
    await ask("shotSet", { x, y, p, pt });
    let at;
    for (let i = changing ? STITCH_FOLLOW_BUSY : STITCH_FOLLOW_TRIES; i > 0; i--) {
      await vsCancel(pauseMs(STITCH_FOLLOW_MS), cancel);
      at = await ask("shotAt", { p });
      if (!at.busy) break;
    }
    if (at.busy) changing = true;
    return at;
  };
  // land scrolls until row is on the tile. go(row) scrolls there, topOf(at)
  // is the first row the tile then shows. A page may land further down, and
  // the rows between would be missing: ask for less, down to the last offset
  // whose span rows still hold this one, or fail.
  const land = async (what, row, span, go, topOf) => {
    let top = row;
    for (const back of [0, 0.25, 0.5, 0.75, 1]) {
      const want = Math.max(0, Math.round(row - back * (span - 1)));
      const at = await go(want);
      top = topOf(at);
      if (top <= row) return at;
      if (!want) break;
    }
    throw new Error(`screenshot: ${what} would not stop at row ${row}: it scrolls past row ${top}, and the rows between would be missing`);
  };
  let acquired = false;
  let tiles = 0;
  try {
    // The acquire itself can hang (a contested debugger target never
    // answers), so it races the cancel too. A completion that lands
    // AFTER the race was lost owns its ref — it releases it here, never
    // in the finally (acquired stays false on that path, so the finally
    // cannot double-release another consumer's session).
    const rawAcquire = debuggerAttach.acquire(tabId, "Page");
    rawAcquire.then(
      () => { if (cancel && cancel.cancelled && !acquired) debuggerAttach.release(tabId).catch(() => {}); },
      () => {},
    );
    await vsCancel(rawAcquire, cancel);
    acquired = true;
    // The debugger's bar resized the page after it was measured: measure
    // again (shotLayout puts the page back first).
    const size = await vsCancel(steadyWindow(tabId), cancel);
    if (size !== measured) {
      lay = await vsCancel(callPage(tabId, "shotLayout", {}, "screenshot"), cancel);
      panels = outermostPanels(lay);
      if (!panels.length || lay.missed) throw retryable("screenshot: the page changed while it was measured");
    }
    const shot = async () => {
      throwIfCancelled();
      tiles++;
      if (tiles > STITCH_MAX_TILES) {
        const over = new Error(`screenshot: stitch exceeded the ${STITCH_MAX_TILES}-capture cap`);
        over.panels = panels.length;
        throw over;
      }
      const res = await vsCancel(
        chrome.debugger.sendCommand({ tabId }, "Page.captureScreenshot", { format: "png" }), cancel);
      if (!res || !res.data) throw new Error("Page.captureScreenshot returned no data");
      return tileBitmap(res.data);
    };
    await setPos(0, 0, -1, 0);
    const first = await shot();
    changing = false; // that tile only gave the scale
    const scale = first.width / lay.vw;
    if (!(scale >= 0.5 && scale <= 4)) throw new Error(`screenshot: implausible tile scale ${scale}`);
    const dev = (css) => { const n = Math.round(css * scale); return (n < 1 && css > 0) ? 1 : n; };
    const shiftAbove = (row) => {
      let s = 0;
      for (const a of panels) { if (a.p.y + a.p.h <= row) s += a.p.sh - a.p.h; }
      return s;
    };
    const finalRow = (row) => row + shiftAbove(row);
    const inPanel = (row) => panels.some((a) => row >= a.p.y && row < a.p.y + a.p.h);
    const finalH = dev(lay.docH + shiftAbove(1e9));
    if (finalH > 16000) throw new Error(`screenshot: stitched image is ${finalH}px tall, over the 16000px cap`);
    const canvas = new OffscreenCanvas(dev(lay.docW), finalH);
    const g = canvas.getContext("2d");
    // 1. Every panel's full content, at its own scroll positions. The
    // page — not the plan — decides the stride, so a snapped scroll can
    // neither skip rows nor tile one row forever.
    const fulls = [];
    for (const a of panels) {
      const p = a.p;
      const full = new OffscreenCanvas(dev(p.w), dev(p.sh));
      const fg = full.getContext("2d");
      let st = 0;
      // The window stays pinned on the panel box for the whole panel:
      // the box is fixed in the document, so scrolling the window by the
      // content offset would push the box itself out of view.
      let sy = 0;
      if (lay.docH > lay.vh) sy = Math.min(Math.max(p.y, 0), lay.docH - lay.vh);
      for (;;) {
        const got = await land("panel", st, Math.min(p.h, lay.vh), (to) => setPos(0, sy, a.i, to),
          (at) => at.pst + Math.max(0, at.y - p.y));
        const tile = await shot();
        const vx = dev(p.x - got.x), vy = dev(p.y - got.y);
        const x0 = Math.max(vx, 0), x1 = Math.min(vx + dev(p.w), tile.width);
        const y0 = Math.max(vy, 0), y1 = Math.min(vy + dev(p.h), tile.height);
        if (x1 <= x0 || y1 <= y0) {
          throw new Error(`screenshot: panel at ${p.x},${p.y} is not visible at window ${got.x},${got.y}`);
        }
        let base = dev(got.pst) + (y0 - vy), sy0 = y0;
        if (base < 0) { sy0 = y0 - base; base = 0; }
        let h = y1 - sy0;
        if (base + h > full.height) h = full.height - base;
        if (h > 0) fg.drawImage(tile, x0, sy0, x1 - x0, h, 0, base, x1 - x0, h);
        const rows = base + Math.max(h, 0);
        let next = Math.round(rows / scale);
        if (next < 1 && rows > 0) next = 1;
        if (next <= st) throw new Error(`screenshot: panel would not scroll (pinned at ${st} of ${p.sh})`);
        st = next;
        if (st >= p.sh) break;
      }
      fulls.push(full);
    }
    // 2. The page rows, skipping the rows panels cover. Driven by ACTUAL
    // scroll positions: a page that snaps is painted where it really is,
    // and one that will not advance fails loudly instead of tiling one
    // row forever.
    const paintStrip = (actualY, lo, hi, tile) => {
      const w = Math.min(dev(lay.docW), tile.width);
      const bounds = [lo, hi];
      for (const a of panels) {
        if (a.p.y + a.p.h > lo && a.p.y < hi) bounds.push(Math.max(a.p.y, lo), Math.min(a.p.y + a.p.h, hi));
      }
      bounds.sort((x, y) => x - y);
      for (let i = 0; i + 1 < bounds.length; i++) {
        const s0 = bounds[i], s1 = bounds[i + 1];
        if (s0 >= s1 || inPanel((s0 + s1) / 2)) continue;
        let srcY0 = dev(s0 - actualY);
        const srcY1 = dev(s1 - actualY);
        if (srcY1 <= 0 || srcY0 >= tile.height) continue;
        let skip = 0;
        if (srcY0 < 0) { skip = -srcY0; srcY0 = 0; }
        let srcH = srcY1 - srcY0;
        if (srcY0 + srcH > tile.height) srcH = tile.height - srcY0;
        if (srcH <= 0) continue;
        g.drawImage(tile, 0, srcY0, w, srcH, 0, dev(finalRow(s0)) + skip, w, srcH);
      }
    };
    let y = 0;
    for (;;) {
      let top = y;
      if (lay.docH > lay.vh) top = Math.min(y, lay.docH - lay.vh);
      const got = await land("page", top, lay.vh, (to) => setPos(0, to, -1, 0), (at) => at.y);
      const tile = await shot();
      const lo = Math.max(y, got.y), hi = Math.min(lay.docH, got.y + lay.vh);
      paintStrip(got.y, lo, hi, tile);
      if (hi <= y) throw new Error(`screenshot: page would not scroll (pinned at ${y} of ${lay.docH})`);
      y = hi;
      if (y >= lay.docH || lay.docH <= lay.vh) break;
    }
    if (await windowSize(tabId) !== size) throw retryable("screenshot: the window changed size during the capture");
    // 3. The panels over their expanded zones.
    panels.forEach((a, i) => {
      g.drawImage(fulls[i], dev(a.p.x), dev(finalRow(a.p.y)));
    });
    const blob = await canvas.convertToBlob({ type: "image/png" });
    const bytes = new Uint8Array(await blob.arrayBuffer());
    return { image: base64Of(bytes), meta: Object.assign({ tiles, panels: panels.length }, changing ? { changing: true, note: STITCH_CHANGING_NOTE } : {}) };
  } catch (e) {
    // takeScreenshot names the panel count in its refusal; stamp it here
    // so every tiling failure carries it, wherever it was thrown.
    if (e && !e.panels) e.panels = panels.length;
    throw e;
  } finally {
    // Restore FIRST: the layout hid fixed elements, so even an attach
    // failure (acquired === false) must reach this line. The restore is
    // time-boxed, never cancel-boxed — a cancelled stitch still needs
    // its page back. Release only what this stitch acquired: releasing
    // an unheld attach would steal another consumer's session, and a
    // late acquire that lost its race already released itself above.
    await restoreStitch(tabId, lay);
    if (acquired) {
      try { await withTimeout(debuggerAttach.release(tabId), STITCH_RESTORE_MS, "debugger release"); }
      catch (_) { /* session already gone */ }
    }
  }
}

// restoreStitch hands the saved layout back to the page — or nothing,
// restoring from the page's live cache when the layout never answered
// (a zeroed layout would land the page at 0,0 instead of where the
// stitch found it). Time-boxed and best-effort: cleanup must settle even
// when the operation already timed out.
async function restoreStitch(tabId, lay) {
  try {
    // null (not a zeroed layout) restores from the page's live cache.
    await withTimeout(callPage(tabId, "shotRestore", lay || null, "screenshot"),
      STITCH_RESTORE_MS, "stitch restore");
  } catch (_) { /* gone, or too slow: nothing more to do */ }
}

// screenshotResult normalises the capture paths onto one envelope.
// Caller (Go side) is responsible for MaxBytes / SavePath
// post-processing; the extension always emits a raw base64 PNG so the
// re-encode/write path lives in one place. extra merges additional
// capture metadata (a stitch reports its tiles/panels) into data.
function screenshotResult(data, tab, method, fullPage, extra) {
  const idx = data.indexOf(",");
  const image = data.startsWith("data:") && idx >= 0 ? data.slice(idx + 1) : data;
  const info = { capture: method, full_page: !!fullPage, tab_id: tab.id };
  if (extra && typeof extra === "object") Object.assign(info, extra);
  return {
    image,
    content: info.note || "",
    tab_id: tab.id,
    url: tab.url || "",
    title: tab.title || "",
    data: JSON.stringify(info),
  };
}

const extractedFrames = new Map();

// textInTab reads visible text without compiling page script (the
// CSP-safe read): an addressed target resolves through the shared frame
// router, while the whole page concatenates every frame's text. Runs in
// the extension's isolated world, so no page CSP directive applies; a
// password input reads as its name only (page.js text).
async function textInTab(tabId, params) {
  params = params || {};
  if (params.selector || params.match_text) {
    return runInTab(tabId, "text", params);
  }
  if (params.element_id > 0) {
    // A read resolves through the CURRENT tab-wide enumeration — the
    // fill-mismatch lock-in protects writes from landing in the wrong
    // field, while a read names whatever the address holds now (what a
    // fresh extract would list). Counted per frame exactly as extract
    // numbers, so [N] reads the Nth listed element.
    const counted = await callFrames(tabId, "count", params);
    let rest = params.element_id;
    for (const f of counted) {
      const n = (f.result && f.result.count) || 0;
      if (rest <= n) {
        return callPage(tabId, "text", Object.assign({}, params, { element_id: rest }), "text", f.frameId);
      }
      rest -= n;
    }
    throw new Error(`text: element index ${params.element_id} out of range`);
  }
  const frames = await callFrames(tabId, "text", params);
  const parts = [];
  let firstError = "";
  for (const f of frameOrder(frames)) {
    const r = f.result;
    if (!r) continue;
    if (typeof r.content === "string" && r.content) parts.push(r.content);
    else if (r.error && !firstError) firstError = r.error;
  }
  if (!parts.length && firstError) throw new Error(firstError);
  return { content: parts.join("\n"), data: JSON.stringify({ frames: parts.length }) };
}

async function extractInTab(tabId, params) {
  params = params || {};
  const frames = await callFrames(tabId, "extract", Object.assign({}, params, { limit: 1e6, offset: 0 }));
  const ordered = frameOrder(frames);
  const byIndex = new Map();
  let base = 0;
  for (const f of ordered) {
    let data = {};
    try { data = JSON.parse(f.result.data || "{}"); } catch (_) { /* empty frame */ }
    for (const e of data.elements || []) byIndex.set(base + e.index, {
      frameId: f.frameId, local: e.index, frameURL: f.result.url,
      identity: { tag: e.tag, name: e.name, label: e.label, stable_id: e.stable_id },
    });
    base += f.result.count || 0;
  }
  extractedFrames.set(tabId, { byIndex, scope: params.scope || "", includeHidden: !!params.include_hidden });
  return mergeExtract(frames, params);
}

// callPage injects page.js (the page-side core; idempotent per frame)
// and calls one of its functions in the same ISOLATED world of one
// frame (default: the top frame). All DOM logic lives in page.js so
// the Go fixture tests exercise the same bytes the extension runs.
async function callPage(tabId, fn, params, what, frameId) {
  const target = frameId ? { tabId, frameIds: [frameId] } : { tabId };
  try {
    await chrome.scripting.executeScript({ target, files: ["guard.js", "page.js"] });
  } catch (e) {
    throw new Error(`${what}: injection failed: ${String((e && e.message) || e)}`);
  }
  return injectOne({
    target,
    args: [fn, params],
    func: (fn, params) => globalThis.__bashyPage[fn](params),
  }, what);
}

// callFrames runs one page.js function in EVERY frame of the tab (top +
// iframes, cross-origin included — <all_urls> is granted) and returns
// [{frameId, result}]. A frame the extension cannot script (a sandboxed
// frame without allow-scripts, a chrome:// or Web Store frame) answers
// null and is skipped. If the all-frames call is refused outright, the
// top frame alone answers.
async function callFrames(tabId, fn, params) {
  try {
    await chrome.scripting.executeScript({ target: { tabId, allFrames: true }, files: ["guard.js", "page.js"] });
    const out = await chrome.scripting.executeScript({
      target: { tabId, allFrames: true },
      args: [fn, params],
      func: (fn, params) => (globalThis.__bashyPage ? globalThis.__bashyPage[fn](params) : null),
    });
    return frameOrder((out || []).map((f) => ({ frameId: f.frameId, result: f.result })));
  } catch (_) {
    const r = await callPage(tabId, fn, params, fn);
    return [{ frameId: 0, result: r }];
  }
}

// injectOne runs one scripting.executeScript and returns the single
// frame's result, converting "no frame" and "the injected function
// threw" into errors.
//
// The old code destructured `[{ result } = {}]` from await and then
// returned `result` with an empty-object fallback. When injection
// failed — the commonest cause
// being an invalid CSS selector, which makes querySelector throw —
// `result` was undefined and the caller got a bare `{}`, which the
// hub reported as `{"success":true}`. A click that resolved nothing
// looked exactly like a click that worked.
// Each of them is marked lost: there is no answer from the page to go by.
async function injectOne(opts, what) {
  const lost = (why) => Object.assign(new Error(`${what}: ${why}`), { lost: true });
  let frames;
  try {
    frames = await chrome.scripting.executeScript(opts);
  } catch (e) {
    throw lost(`injection failed: ${String((e && e.message) || e)}`);
  }
  if (!frames || frames.length === 0) {
    throw lost(`no frame answered (page may have navigated away)`);
  }
  const frame = frames[0];
  if (frame && frame.error) {
    const msg = frame.error.message || String(frame.error);
    throw lost(msg);
  }
  if (frame.result === undefined || frame.result === null) {
    throw lost(`script returned no result (it threw, or the frame was replaced)`);
  }
  return frame.result;
}

// runInTab runs click/type/select/scroll/text in the frame that holds
// the target: an index is tab-wide (as extract numbers it) and maps to
// one frame; a selector or text is tried in frame order until a frame
// finds it. An unaddressed scroll stays on the top frame's window.
async function runInTab(tabId, kind, params) {
  if (kind === "scroll" && !(params.element_id > 0 || params.selector || params.match_text)) {
    return callPage(tabId, kind, params, kind);
  }
  // typeTrusted makes the second attempt here, not the page.
  if (kind === "type" || kind === "guardFill") params = Object.assign({}, params, { trusted: true });
  let frameId = 0, local = params, result = null;
  const qualified = parseFrameSelector(params.selector);
  if (qualified) params = Object.assign({}, params, { selector: qualified.selector });
  const counted = await callFrames(tabId, "count", params);
  if (params.element_id > 0) {
    const snapshot = extractedFrames.get(tabId);
    const at = snapshot && snapshot.byIndex.get(params.element_id);
    if (!at || snapshot.scope !== (params.scope || "") || snapshot.includeHidden !== !!params.include_hidden)
      throw new Error(`${kind}: guard:fill-mismatch: index ${params.element_id} has no matching extract identity`);
    const current = counted.find((f) => f.frameId === at.frameId);
    if (!current || (current.result.url && at.frameURL && current.result.url !== at.frameURL))
      throw new Error(`${kind}: guard:fill-mismatch: frame for index ${params.element_id} changed`);
    frameId = at.frameId;
    local = Object.assign({}, params, { element_id: at.local, expected_identity: at.identity });
    result = await callPage(tabId, kind, local, kind, frameId);
  } else if (qualified) {
    if (!counted.some((f) => f.frameId === qualified.frameId))
      throw new Error(`${kind}: frame ${qualified.frameId} is gone`);
    frameId = qualified.frameId;
    result = await callPage(tabId, kind, params, kind, frameId);
  } else
  if (counted.length > 1) {
      for (const f of counted) {
        const r = await callPage(tabId, kind, params, kind, f.frameId);
        if (r && r.notfound && !result) { result = r; continue; }
        if (r && r.notfound) continue;
        result = r; frameId = f.frameId;
        break;
      }
  } else {
    result = await callPage(tabId, kind, params, kind);
  }
  if ((kind === "type" || kind === "guardFill") && result && result.retry_trusted) {
    result = await typeTrusted(tabId, local, result, frameId);
  }
  if (result && result.error) {
    throw new Error(result.error);
  }
  if (result && frameId) result.frame_id = frameId;
  return result;
}

// Bounds for clickObserved. The page-side watch (page.js click) is
// ~350ms; the extra time covers a navigation unloading that world and
// the debugger's dialog event arriving.
const CLICK_PENDING_MS = 4000;
const CLICK_SETTLE_MS = 150;
const CLICK_UNLOAD_MS = 600;
const CLICK_ATTACH_MS = 1500;

// clickObserved wraps the page-side click with the two effects a
// content script cannot see: a real navigation (including a reload to
// the SAME URL, which tabs.onUpdated reports as status "loading") and a
// native JS dialog (alert/confirm/prompt, announced by the debugger's
// Page.javascriptDialogOpening). A native dialog blocks the page's main
// thread, so the injected click never returns; the dialog event ends
// the wait and the dialog is left OPEN for the operator — nothing here
// ever answers it.
async function clickObserved(tabId, params) {
  let navigated = false, dialog = false;
  const onUpdated = (id, info) => { if (id === tabId && info && info.status === "loading") navigated = true; };
  const onEvent = (src, method) => {
    if (src && src.tabId === tabId && method === "Page.javascriptDialogOpening") dialog = true;
  };
  chrome.tabs.onUpdated.addListener(onUpdated);
  chrome.debugger.onEvent.addListener(onEvent);
  let attached = false;
  try {
    // Best effort: a tab another debugger owns still clicks, it just
    // cannot report a native dialog.
    // Bounded: a hung attach must not stall the click. A late acquire
    // that finishes after the deadline releases its own ref.
    let acquireTimedOut = false;
    const acq = debuggerAttach.acquire(tabId, "Page").then(
      () => { if (acquireTimedOut) debuggerAttach.release(tabId).catch(() => {}); return true; },
      () => false);
    const acqTimer = new Promise((res) => setTimeout(() => res("timeout"), CLICK_ATTACH_MS));
    const got = await Promise.race([acq, acqTimer]);
    if (got === true) attached = true; else if (got === "timeout") acquireTimedOut = true;
    let settled = null;
    runInTab(tabId, "click", params).then((r) => { settled = { r }; }, (e) => { settled = { e }; });
    const pause = (ms) => new Promise((res) => setTimeout(res, ms));
    const start = Date.now();
    let unloadAt = 0;
    while (!settled && !dialog && Date.now() - start < CLICK_PENDING_MS) {
      await pause(25);
      if (navigated && !unloadAt) unloadAt = Date.now();
      if (unloadAt && Date.now() - unloadAt > CLICK_UNLOAD_MS) break;
    }
    if (!settled && !dialog && !navigated) {
      throw new Error("click: the page did not answer within " + CLICK_PENDING_MS + "ms (busy script, or a dialog this browser could not report)");
    }
    // The page answered that there is nothing to click: whatever the tab did
    // meanwhile, this click did not do it.
    if (settled && settled.e && !settled.e.lost) throw settled.e;
    if (settled && settled.e && !dialog && !navigated) {
      // The world may have gone with a navigation whose event is still in flight.
      await pause(CLICK_UNLOAD_MS);
      if (!dialog && !navigated) throw settled.e;
    } else if (settled && !dialog && !navigated) {
      await pause(CLICK_SETTLE_MS);
    }
    const effect = dialog ? "dialog" : navigated ? "navigated" : null;
    if (!effect) return settled.r;
    let data = {};
    if (settled && settled.r && settled.r.data) { try { data = JSON.parse(settled.r.data); } catch (_) { data = {}; } }
    data.effect = effect;
    const out = Object.assign({}, settled && settled.r, { content: `clicked: ${effect}`, data: JSON.stringify(data) });
    return out;
  } finally {
    chrome.tabs.onUpdated.removeListener(onUpdated);
    chrome.debugger.onEvent.removeListener(onEvent);
    if (attached) {
      await Promise.race([
        debuggerAttach.release(tabId).catch(() => {}),
        new Promise((res) => setTimeout(res, CLICK_ATTACH_MS)),
      ]);
    }
  }
}

// typeTrusted is the fallback for fields that reject synthetic input
// (masks, isTrusted checks, frameworks that reset on render): focus +
// select the field, insert the text through chrome.debugger
// Input.insertText (a real IME-style insert), then verify the value.
// Reports the page's own mismatch if the trusted path is unavailable.
const TYPE_TRUSTED_MS = 1040; // a slow editor's time to show it, as page.js TYPE_WAIT_MS
async function typeTrusted(tabId, params, synthetic, frameId) {
  const text = params.text || "";
  try {
    await debuggerAttach.acquire(tabId, null);
    try {
      // Focused only now: attaching takes time, and the page moves on.
      const focus = await callPage(tabId, "focusTarget", params, "type", frameId);
      if (focus && !focus.ok) return focus;
      if (text === "") {
        await dispatchTrustedKey(tabId, "Delete", []);
      } else {
        await chrome.debugger.sendCommand({ tabId }, "Input.insertText", { text });
      }
    } finally {
      await debuggerAttach.release(tabId);
    }
  } catch (e) {
    return { error: `${synthetic.error} (trusted retry unavailable: ${String((e && e.message) || e)})` };
  }
  let read = null;
  for (let left = TYPE_TRUSTED_MS; left > 0; left -= 80) {
    await new Promise((res) => setTimeout(res, 80));
    read = await callPage(tabId, "readTyped", { last: left <= 80 }, "type", frameId);
    if (read.done) break;
  }
  return read;
}

// guardFill types an operator's admitted answer (page.js guardFill), with the
// trusted-input fallback type uses, then answers the page's own VERIFICATION
// of the field: verified "match" | "mismatch" plus field_len and value_len.
// A fill that did not stick is a mismatch (reported, not hidden); only a
// field that cannot be found or read is an error. Whatever goes wrong, the
// error is generic, and no read-back of the field — the trusted retry's
// result carries one — leaves here: the answer is rebuilt from the verdict.
// The error names only a fixed cause code (fillCause), so a live failure is
// diagnosable without the page's own message, which can quote the field.
async function guardFill(tabId, params) {
  let r = null;
  try {
    r = await runInTab(tabId, "guardFill", params);
  } catch (_) { r = null; }
  if (!r || typeof r.verified !== "string") {
    try {
      r = await runInTab(tabId, "guardVerify", params);
    } catch (e) {
      throw new Error(`guard_fill: the operator's answer could not be filled (cause: ${fillCause(e)})`);
    }
  }
  const v = {
    verified: r.verified === "match" ? "match" : "mismatch",
    field_len: Number(r.field_len) | 0,
    value_len: Number(r.value_len) | 0,
  };
  return Object.assign({ content: "filled", data: JSON.stringify(v) }, v);
}

// fillCause maps a failed fill to a fixed code: never the message itself.
function fillCause(e) {
  const m = String((e && e.message) || e);
  if (/injection failed/.test(m)) return "inject-failed";
  if (/no frame answered|returned no result/.test(m)) return "no-frame";
  if (/no element|out of range|only hidden|no selector|equally|not a valid CSS/.test(m)) return "not-found";
  return "page-error";
}

// guardFocus brings the driven tab to the operator's attention and puts the
// caret in the refused field, so the human types the value into the page
// themselves — it never travels through bashy.
async function guardFocus(tabId, params) {
  try {
    const tab = await chrome.tabs.update(tabId, { active: true });
    if (tab && tab.windowId !== undefined) await chrome.windows.update(tab.windowId, { focused: true });
  } catch (_) { /* best effort: the field is still focused below */ }
  return runInTab(tabId, "guardFocus", params);
}

// dispatchEventInTab fires a named DOM event from the extension's
// ISOLATED world. A page whose CSP omits 'unsafe-eval' disables
// `evaluate` entirely, and the usual workaround — "click whatever
// element happens to share the handler" — is not always available.
// Nothing here is compiled from a string, so no CSP directive applies.
async function dispatchEventInTab(tabId, params) {
  const name = (params && params.event || "").trim();
  if (!name) throw new Error("dispatch_event: event name required");
  const selector = params.selector || "";
  const call = { event: name, detail: params.detail || "", selector };
  if (!selector || selector === "document") {
    const r = await callPage(tabId, "dispatch", call, "dispatch_event");
    if (r && r.error) throw new Error(r.error);
    return r;
  }
  const q = parseFrameSelector(selector);
  if (q) {
    call.selector = q.selector;
    const r = await callPage(tabId, "dispatch", call, "dispatch_event", q.frameId);
    if (r && r.error) throw new Error(r.error);
    return r;
  }
  let miss = null;
  for (const f of await callFrames(tabId, "count", {})) {
    const r = await callPage(tabId, "dispatch", call, "dispatch_event", f.frameId);
    if (r && r.notfound) { miss = miss || r; continue; }
    if (r && r.error) throw new Error(r.error);
    return r;
  }
  throw new Error(miss ? miss.error : `dispatch_event: no element matches ${JSON.stringify(selector)}`);
}

async function evaluateInTab(tabId, script) {
  if (!script) throw new Error("evaluate: script required");
  // Run in the MAIN world so the script sees the page's globals
  // (matches chromedp.Evaluate semantics on probe/solo).
  const [{ result } = {}] = await chrome.scripting.executeScript({
    target: { tabId },
    args: [script],
    world: "MAIN",
    func: (src) => {
      // Result sanitization: raw password-input values never leave the tab.
      const secrets = () => {
        const out = [];
        const walk = (root) => {
          for (const el of root.querySelectorAll("*")) {
            if (el.tagName === "INPUT" && (el.getAttribute("type") || "").toLowerCase() === "password" && el.value) out.push(String(el.value));
            if (el.shadowRoot) walk(el.shadowRoot);
            if (el.tagName === "IFRAME" || el.tagName === "FRAME") {
              let d = null;
              try { d = el.contentDocument; } catch (_) { /* inaccessible */ }
              if (d) { try { walk(d); } catch (_) { /* skip */ } }
            }
          }
        };
        try { walk(document); } catch (_) { /* detached */ }
        return out;
      };
      const MARK = "[guarded:password]";
      const redact = (v, pw, seen) => {
        if (!pw.length) return v;
        if (typeof v === "string") {
          for (const p of pw) { if (v === p) return MARK; if (p.length >= 4 && v.includes(p)) v = v.split(p).join(MARK); }
          return v;
        }
        if (typeof v === "number" || typeof v === "bigint") return pw.includes(String(v)) ? MARK : v;
        if (!v || typeof v !== "object" || seen.has(v)) return v;
        seen.add(v);
        if (typeof v.toJSON === "function") { try { return redact(v.toJSON(), pw, seen); } catch (_) { return v; } }
        if (Array.isArray(v)) return v.map((e) => redact(e, pw, seen));
        const o = {};
        for (const k of Object.keys(v)) o[k] = redact(v[k], pw, seen);
        return o;
      };
      const before = secrets();
      const stringify = (v) => {
        v = redact(v, before.concat(secrets()), new WeakSet());
        if (v === undefined) return "";
        if (typeof v === "string") return v;
        try { return JSON.stringify(v); } catch (_) { return String(v); }
      };
      let value;
      try {
        value = (new Function("return (" + src + ")"))();
      } catch (e1) {
        try {
          value = (new Function(src))();
        } catch (e2) {
          return { error: String(e1 && e1.message || e1) };
        }
      }
      if (value && typeof value.then === "function") {
        return value.then(
          (r) => ({ value: stringify(r) }),
          (e) => ({ error: String(e && e.message || e) })
        );
      }
      return { value: stringify(value) };
    },
  });
  if (result && result.error) throw new Error(result.error);
  return { data: result ? result.value : "" };
}

async function waitForSelector(tabId, params) {
  const sel = params.selector;
  if (!sel) throw new Error("wait_for_selector: selector required");
  const timeoutMs = params.timeout_ms && params.timeout_ms > 0 ? params.timeout_ms : 5000;
  const state = params.state || "visible";
  const q = parseFrameSelector(sel);
  const call = { selector: q ? q.selector : sel };
  const deadline = Date.now() + timeoutMs;
  do {
    let matches = 0, visible = 0;
    if (q) {
      const r = await callPage(tabId, "probe", call, "wait_for_selector", q.frameId);
      if (r.error) throw new Error(`wait_for_selector: ${r.error}`);
      matches = r.matches; visible = r.visible;
    } else {
      for (const f of await callFrames(tabId, "probe", call)) {
        if (f.result.error) throw new Error(`wait_for_selector: ${f.result.error}`);
        matches += f.result.matches; visible += f.result.visible;
      }
    }
    if (state === "detached" ? matches === 0 : state === "attached" ? matches > 0 : visible > 0) {
      return { data: `state=${state}` };
    }
    await new Promise((r) => setTimeout(r, 100));
  } while (Date.now() < deadline);
  throw new Error(`wait_for_selector: timeout after ${timeoutMs}ms (state=${state})`);
}

// resolveKeyTarget focuses the one visible element selector names, in the
// frame that holds it. Missing, hidden-only, ambiguous or unfocusable
// targets throw BEFORE any key event is sent.
async function resolveKeyTarget(tabId, selector) {
  const q = parseFrameSelector(selector);
  const call = { selector: q ? q.selector : selector };
  let frameId = 0;
  if (q) {
    frameId = q.frameId;
  } else {
    const holders = [];
    let matches = 0;
    for (const f of await callFrames(tabId, "probe", call)) {
      if (f.result.error) throw new Error(`keyboard_press: ${f.result.error}`);
      matches += f.result.matches;
      if (f.result.visible) holders.push({ frameId: f.frameId, n: f.result.visible });
    }
    if (!matches) throw new Error(`keyboard_press: no element matches ${JSON.stringify(selector)}`);
    if (!holders.length) throw new Error(`keyboard_press: ${JSON.stringify(selector)} matches only hidden elements`);
    if (holders.length > 1 || holders[0].n > 1) throw new Error(`keyboard_press: ${JSON.stringify(selector)} is ambiguous (matches ${holders.reduce((a, h) => a + h.n, 0)} visible elements)`);
    frameId = holders[0].frameId;
  }
  const r = await callPage(tabId, "keyFocus", call, "keyboard_press", frameId);
  if (r.error) throw new Error(r.error.startsWith("keyboard_press") ? r.error : `keyboard_press: ${r.error}`);
  return frameId;
}

async function keyboardPress(tabId, params) {
  if (!params.key) throw new Error("keyboard_press: key required");
  // Prefer chrome.debugger + Input.dispatchKeyEvent for trusted
  // keystrokes (manifest 0.4.0). Falls back to the synthetic
  // KeyboardEvent path if the debugger attach fails — for example
  // if DevTools is open on the same tab.
  let frameId = 0;
  if (params.selector) frameId = await resolveKeyTarget(tabId, params.selector);
  try {
    await dispatchTrustedKey(tabId, params.key, params.modifiers || []);
    return { data: "pressed=" + params.key + " (trusted)" };
  } catch (e) {
    // Fall back to synthetic events.
    console.warn("ycode-live: trusted key dispatch failed, falling back", e);
  }
  const result = await callPage(tabId, "keySynthetic", { key: params.key, modifiers: params.modifiers || [] }, "keyboard_press", frameId);
  if (result && result.error) throw new Error(result.error);
  return { data: "pressed=" + params.key + " (synthetic)" };
}

// dispatchTrustedKey attaches chrome.debugger to the target tab,
// dispatches a real Input.dispatchKeyEvent pair (keyDown + keyUp),
// then detaches. Modifiers map to the CDP bitfield. Throws on any
// failure — the caller falls back to a synthetic KeyboardEvent.
const KEY_TO_CODE = {
  Enter: { code: "Enter", windowsVirtualKeyCode: 13 },
  Tab: { code: "Tab", windowsVirtualKeyCode: 9 },
  Escape: { code: "Escape", windowsVirtualKeyCode: 27 },
  Backspace: { code: "Backspace", windowsVirtualKeyCode: 8 },
  Delete: { code: "Delete", windowsVirtualKeyCode: 46 },
  ArrowUp: { code: "ArrowUp", windowsVirtualKeyCode: 38 },
  ArrowDown: { code: "ArrowDown", windowsVirtualKeyCode: 40 },
  ArrowLeft: { code: "ArrowLeft", windowsVirtualKeyCode: 37 },
  ArrowRight: { code: "ArrowRight", windowsVirtualKeyCode: 39 },
  Home: { code: "Home", windowsVirtualKeyCode: 36 },
  End: { code: "End", windowsVirtualKeyCode: 35 },
  PageUp: { code: "PageUp", windowsVirtualKeyCode: 33 },
  PageDown: { code: "PageDown", windowsVirtualKeyCode: 34 },
};

async function dispatchTrustedKey(tabId, key, modifiers) {
  const target = { tabId: tabId };
  const mods = new Set(modifiers.map((m) => String(m).toLowerCase()));
  // CDP modifier bitfield: 1=Alt, 2=Ctrl, 4=Meta, 8=Shift.
  let modBits = 0;
  if (mods.has("alt")) modBits |= 1;
  if (mods.has("control") || mods.has("ctrl")) modBits |= 2;
  if (mods.has("meta") || mods.has("cmd") || mods.has("command")) modBits |= 4;
  if (mods.has("shift")) modBits |= 8;

  // Input.* commands don't need a domain enable; pass null so the
  // manager only handles attach refcount.
  await debuggerAttach.acquire(tabId, null);
  try {
    const named = KEY_TO_CODE[key];
    const isPrintable = key.length === 1;
    const base = named
      ? { key: key, code: named.code, windowsVirtualKeyCode: named.windowsVirtualKeyCode, modifiers: modBits }
      : { key: key, code: isPrintable ? "Key" + key.toUpperCase() : key, modifiers: modBits };
    const keyDown = Object.assign({ type: isPrintable ? "keyDown" : "rawKeyDown" }, base);
    if (isPrintable) keyDown.text = key;
    await chrome.debugger.sendCommand(target, "Input.dispatchKeyEvent", keyDown);
    await chrome.debugger.sendCommand(target, "Input.dispatchKeyEvent", Object.assign({ type: "keyUp" }, base));
  } finally {
    await debuggerAttach.release(tabId);
  }
}

async function clipboardRead(tabId) {
  // navigator.clipboard requires a focused, secure-context page. We
  // run in the page's MAIN world; the extension's clipboardRead
  // permission grants the underlying access. Many sites strip the
  // permission with a page-level CSP, so callers should expect this
  // to fail on locked-down pages.
  const [{ result } = {}] = await chrome.scripting.executeScript({
    target: { tabId },
    world: "MAIN",
    func: async () => {
      try {
        const v = await navigator.clipboard.readText();
        return { value: v };
      } catch (e) {
        return { error: String(e && e.message || e) };
      }
    },
  });
  if (result && result.error) throw new Error("clipboard_read: " + result.error);
  return { data: (result && result.value) || "" };
}

async function clipboardWrite(tabId, params) {
  const text = params.text || "";
  const [{ result } = {}] = await chrome.scripting.executeScript({
    target: { tabId },
    args: [text],
    world: "MAIN",
    func: async (text) => {
      try {
        await navigator.clipboard.writeText(text);
        return { ok: true };
      } catch (e) {
        return { error: String(e && e.message || e) };
      }
    },
  });
  if (result && result.error) throw new Error("clipboard_write: " + result.error);
  return { content: "wrote " + text.length + " chars" };
}

async function storageGet(tabId, params) {
  const kind = (params.storage || "local").toLowerCase();
  if (kind !== "local" && kind !== "session") {
    throw new Error(`storage_get: unknown storage "${params.storage}" (local|session)`);
  }
  const [{ result } = {}] = await chrome.scripting.executeScript({
    target: { tabId },
    args: [kind, params.key || ""],
    world: "MAIN",
    func: (kind, key) => {
      const s = kind === "session" ? sessionStorage : localStorage;
      if (key) return { value: JSON.stringify({ key: key, value: s.getItem(key) }) };
      const out = {};
      for (let i = 0; i < s.length; i++) {
        const k = s.key(i);
        out[k] = s.getItem(k);
      }
      return { value: JSON.stringify(out) };
    },
  });
  return { data: (result && result.value) || "{}" };
}

const TAB_ACTIONS = ["list", "switch", "new", "close"];

function tabRecord(t, i, driven) {
  return {
    index: i + 1,
    id: t.id,
    title: t.title || "",
    url: t.url || "",
    active: !!t.active,
    driven: t.id === driven,
    window_id: t.windowId,
  };
}

// selectTab resolves a tab from whichever address the caller gave.
// Index is kept for compatibility, but --id / --url / --title are the
// stable forms: an index captured at the start of a script is stale
// the moment any tab opens or closes, which is a race no caller can
// win. An ambiguous substring is an error listing the candidates,
// never a silent pick of the first.
function selectTab(tabs, params, driven) {
  const wantURL = (params.match_url || "").toLowerCase();
  const wantTitle = (params.match_title || "").toLowerCase();
  if (wantURL || wantTitle) {
    const hits = tabs.filter((t) => {
      if (params.by_id && params.tab_id && t.id !== params.tab_id) return false;
      if (wantURL && (t.url || "").toLowerCase().indexOf(wantURL) < 0) return false;
      if (wantTitle && (t.title || "").toLowerCase().indexOf(wantTitle) < 0) return false;
      return true;
    });
    const what = wantURL
      ? `url containing ${JSON.stringify(params.match_url)}`
      : `title containing ${JSON.stringify(params.match_title)}`;
    if (hits.length === 0) throw new Error(`tabs: no tab with ${what}`);
    if (hits.length > 1) {
      const lines = hits.map((t, i) => `  [${i + 1}] ${t.title || ""} — ${t.url || ""}`);
      throw new Error(`tabs: ${hits.length} tabs match ${what}; be more specific:\n${lines.join("\n")}`);
    }
    return hits[0];
  }
  if (params.by_id && params.tab_id) {
    const t = tabs.find((x) => x.id === params.tab_id);
    if (!t) throw new Error(`tabs: no tab with id ${params.tab_id}`);
    return t;
  }
  const idx = (params.tab_id || 1) - 1;
  if (idx < 0 || idx >= tabs.length) {
    throw new Error(`tabs: index ${idx + 1} out of range (${tabs.length} tabs open)`);
  }
  return tabs[idx];
}

async function handleTabs(params) {
  const action = params.action || "list";
  if (!TAB_ACTIONS.includes(action)) {
    throw new Error(
      `unknown tab action ${JSON.stringify(action)}; expected one of: ${TAB_ACTIONS.join(", ")}`
    );
  }
  const driven = activeTabId;
  if (action === "list") {
    let tabs = await chrome.tabs.query({});
    const wantURL = (params.match_url || "").toLowerCase();
    const wantTitle = (params.match_title || "").toLowerCase();
    if (wantURL) tabs = tabs.filter((t) => (t.url || "").toLowerCase().indexOf(wantURL) >= 0);
    if (wantTitle) tabs = tabs.filter((t) => (t.title || "").toLowerCase().indexOf(wantTitle) >= 0);
    const records = tabs.map((t, i) => tabRecord(t, i, driven));
    const lines = records.map(
      (r) => `[${r.index}]${r.driven ? " *" : ""} ${r.title}\n    ${r.url}`
    );
    return {
      content: lines.join("\n"),
      data: JSON.stringify(records),
      total: records.length,
      tab_id: driven || 0,
    };
  }
  if (action === "switch") {
    const tabs = await chrome.tabs.query({});
    const t = selectTab(tabs, params, driven);
    activeTabId = t.id;
    rememberIntent();
    await chrome.tabs.update(t.id, { active: true });
    return {
      content: `switched to ${t.title || t.url || t.id}`,
      url: t.url || "",
      title: t.title || "",
      tab_id: t.id,
      data: JSON.stringify(tabRecord(t, tabs.indexOf(t), t.id)),
    };
  }
  if (action === "new") {
    const t = await chrome.tabs.create({ url: params.url || "about:blank" });
    activeTabId = t.id;
    rememberIntent();
    return {
      content: `opened tab ${t.id}`,
      url: t.url || "",
      tab_id: t.id,
      data: JSON.stringify(tabRecord(t, 0, t.id)),
    };
  }
  // close
  const tabs = await chrome.tabs.query({});
  const target = (params.tab_id || params.match_url || params.match_title)
    ? selectTab(tabs, params, driven)
    : { id: await targetTabId() };
  await chrome.tabs.remove(target.id);
  if (activeTabId === target.id) activeTabId = null;
  return { content: `closed tab ${target.id}`, tab_id: target.id };
}

// --- DevTools-flavored actions (network_list / console_get / perf_* /
//     lighthouse). Match probe response shapes so the agent sees
//     identical JSON across modes. ----------------------------------

async function networkList(tabId) {
  // Sticky acquire — Network keeps recording after the read so a
  // follow-up call sees more entries. Caller pays no extra detach cost
  // on each read.
  await debuggerAttach.acquire(tabId, "Network");
  return { data: JSON.stringify({ count: netRing.length, entries: netRing }) };
}

async function consoleGet(tabId) {
  await debuggerAttach.acquire(tabId, "Runtime");
  return { data: JSON.stringify({ count: consoleRing.length, entries: consoleRing }) };
}

async function perfStart(tabId) {
  if (traceState.active) {
    throw new Error("perf_start: trace already active — call perf_stop first");
  }
  // Tracing.start enables the domain itself; no <Domain>.enable needed.
  await debuggerAttach.acquire(tabId, null);
  try {
    await chrome.debugger.sendCommand({ tabId }, "Tracing.start", {
      transferMode: "ReportEvents",
    });
  } catch (e) {
    await debuggerAttach.release(tabId);
    throw e;
  }
  traceState.active = true;
  traceState.startedAt = Date.now();
  traceState.eventCount = 0;
  return { data: "tracing started" };
}

async function perfStop(tabId) {
  if (!traceState.active) {
    throw new Error("perf_stop: no active trace");
  }
  const startedAt = traceState.startedAt;
  try {
    await chrome.debugger.sendCommand({ tabId }, "Tracing.end");
  } catch (e) {
    // Best-effort cleanup; surface the error.
    traceState.active = false;
    await debuggerAttach.release(tabId);
    throw e;
  }
  // Drain the final dataCollected events; CDP buffers them after End().
  // 250ms matches probe.doPerfStop.
  await new Promise((r) => setTimeout(r, 250));
  const count = traceState.eventCount;
  traceState.active = false;
  await debuggerAttach.release(tabId);
  return {
    data: JSON.stringify({
      duration_ms: Date.now() - startedAt,
      event_count: count,
      note: "raw trace events are dropped after counting — perf_stop returns aggregate only",
    }),
  };
}

async function lighthouse(tabId) {
  // Mirrors probe's lighthouseScript verbatim so agents get identical
  // JSON across modes. Not full Lighthouse — Core Web Vitals + Navigation
  // Timing only. No chrome.debugger needed; runs as a MAIN-world script.
  const [{ result } = {}] = await chrome.scripting.executeScript({
    target: { tabId },
    world: "MAIN",
    func: () => {
      const out = {
        mode: "core-web-vitals",
        paint: {},
        navigation: {},
        largest_contentful_paint_ms: null,
        cumulative_layout_shift: null,
        first_input_delay_ms: null,
        resource_count: 0,
        notes: [],
      };
      try {
        for (const p of performance.getEntriesByType("paint")) {
          out.paint[p.name.replace(/-/g, "_")] = Math.round(p.startTime);
        }
        const nav = performance.getEntriesByType("navigation")[0];
        if (nav) {
          out.navigation = {
            ttfb_ms: Math.round(nav.responseStart - nav.requestStart),
            dom_content_loaded_ms: Math.round(nav.domContentLoadedEventEnd),
            load_event_ms: Math.round(nav.loadEventEnd),
            transfer_size: nav.transferSize,
            encoded_body_size: nav.encodedBodySize,
            type: nav.type,
          };
        }
        const lcps = performance.getEntriesByType("largest-contentful-paint");
        if (lcps && lcps.length) {
          out.largest_contentful_paint_ms = Math.round(lcps[lcps.length - 1].startTime);
        }
        let cls = 0;
        for (const ls of performance.getEntriesByType("layout-shift")) {
          if (!ls.hadRecentInput) cls += ls.value;
        }
        out.cumulative_layout_shift = Number(cls.toFixed(4));
        const fids = performance.getEntriesByType("first-input");
        if (fids && fids.length) {
          out.first_input_delay_ms = Math.round(fids[0].processingStart - fids[0].startTime);
        }
        out.resource_count = performance.getEntriesByType("resource").length;
        if (out.largest_contentful_paint_ms === null) {
          out.notes.push("LCP not yet observed — observer needs to have run since page load. Navigate and wait a beat.");
        }
        if (out.first_input_delay_ms === null) {
          out.notes.push("FID not observed — fires only on the first user interaction.");
        }
      } catch (e) {
        out.error = String(e);
      }
      return JSON.stringify(out);
    },
  });
  return { data: result || "{}" };
}

// openBeside opens a copy sheet served by THIS hub (http://127.0.0.1:PORT/
// sheet/TOKEN, nothing else) beside the driven tab, so the human pastes with
// the sheet and the form side by side. Chrome 155+ splits the two tabs
// (tabs.create splitWithTabId, no extra permission); older browsers, or a
// tab that is already split, get the sheet as the adjacent tab instead.
async function openBeside(tabId, params) {
  const url = String((params && params.url) || "");
  const port = connectedPort || DEFAULT_PORT;
  const allowed = [`http://127.0.0.1:${port}/sheet/`, `http://localhost:${port}/sheet/`];
  if (!allowed.some((p) => url.startsWith(p))) {
    throw new Error("open_beside: only this hub's copy-sheet URLs may be opened");
  }
  return createBeside(await chrome.tabs.get(tabId), url);
}

// createBeside opens url next to tab: split view where Chrome has it, the
// adjacent tab otherwise.
async function createBeside(tab, url) {
  try {
    const sheet = await chrome.tabs.create({ url, splitWithTabId: tab.id });
    // Report split only when Chrome actually paired the tabs: a browser
    // that predates split view may accept the option and ignore it.
    const split = typeof sheet.splitViewId === "number" && sheet.splitViewId !== -1;
    return { split, sheet_tab_id: sheet.id };
  } catch (e) {
    const sheet = await chrome.tabs.create({ url, windowId: tab.windowId, index: tab.index + 1, active: true });
    return { split: false, sheet_tab_id: sheet.id, reason: String((e && e.message) || e) };
  }
}

// openAssistant serves the popup's "Open in my assistant": the assistant's
// own UI opens beside the tab the human is on, as a top-level tab (a vendor
// UI is never framed). The address is the hub's data; only a web address is
// opened, and nothing is typed or sent there.
async function openAssistant(msg) {
  let u;
  try { u = new URL(String((msg && msg.url) || "")); } catch (_) { u = null; }
  const loopback = u && u.protocol === "http:" && (u.hostname === "127.0.0.1" || u.hostname === "localhost");
  if (!u || u.username || u.password || !(u.protocol === "https:" || loopback)) {
    return { ok: false, error: "the assistant's address is not a web address" };
  }
  try {
    const tab = await chrome.tabs.get(msg.tabId);
    return { ok: true, ...(await createBeside(tab, u.href)) };
  } catch (e) {
    return { ok: false, error: String((e && e.message) || e) };
  }
}
