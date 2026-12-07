// ycode-live extension — popup
//
// Lets the user pick the port the Go-side hub is listening on
// (defaults to 58082, persists via chrome.storage.local), and
// connect/disconnect the extension to it. Connecting also captures
// the currently-active tab so requests target it.
//
// Also renders a live debug-log panel of recent tool calls fed from
// background.js over a long-lived chrome.runtime.connect port.

document.getElementById("version").textContent =
  "v" + chrome.runtime.getManifest().version;

const portEl = document.getElementById("port");
const connectBtn = document.getElementById("connect");
const disconnectBtn = document.getElementById("disconnect");
const statusEl = document.getElementById("status");
const debugListEl = document.getElementById("debug-list");
const mirrorEl = document.getElementById("mirror");
const clearEl = document.getElementById("clear");
const popoutEl = document.getElementById("popout");

// When loaded with ?windowed=1 we're in the detached resizable window —
// the body fills the viewport and the pop-out button hides itself.
const isWindowed = new URLSearchParams(location.search).has("windowed");
if (isWindowed) {
  document.body.classList.add("windowed");
  popoutEl.style.display = "none";
}

// One hub on 58082 serves every browser and profile. A port the user typed
// is kept; otherwise the field shows that one.
const DEFAULT_HUB_PORT = 58082;
portEl.value = DEFAULT_HUB_PORT;
chrome.storage.local.get(["port", "portSetByUser"], ({ port, portSetByUser }) => {
  if (portSetByUser && typeof port === "number" && port > 0) portEl.value = port;
});
portEl.addEventListener("change", () => {
  chrome.storage.local.set({ portSetByUser: parseInt(portEl.value, 10) !== DEFAULT_HUB_PORT });
});

function setStatus(cls, text) {
  statusEl.className = cls;
  statusEl.textContent = text;
}

// --- route: is the selected tab the one a Bashy agent drives? ---
//
// The extension's worker holds the route (tab + agent + chat, for this
// socket). The popup only shows it, offers an explicit Focus, and lets the
// note follow it when the selected tab is the driven one. No route, or a
// stale one, leaves the manual recipient exactly as it was.
const routeEl = document.getElementById("route");
const routeTextEl = document.getElementById("route-text");
const routeListEl = document.getElementById("route-list");
let activeRoute = null; // the route the selected tab follows, else null

async function tabTitle(r) {
  try {
    const t = await chrome.tabs.get(r.tabId);
    return (t && (t.title || t.url)) || `tab ${r.tabId}`;
  } catch (_) {
    return `tab ${r.tabId}`;
  }
}

// One compact row per current route: the tab's real title, the agent's
// stable colour and name, and an explicit Focus for that tab.
async function renderRows(routes, selId) {
  const titles = await Promise.all(routes.map(tabTitle));
  routeListEl.replaceChildren();
  routes.forEach((r, i) => {
    const row = document.createElement("div");
    row.className = "route-row";
    row.setAttribute("data-tab-id", String(r.tabId));
    row.setAttribute("data-agent", r.agent);
    const sw = document.createElement("span");
    sw.className = "swatch";
    sw.setAttribute("data-color", r.color || "");
    sw.setAttribute("style", `background:${r.color || "#6d28d9"}`);
    const name = document.createElement("span");
    name.className = "agent";
    name.textContent = r.agent + (r.stale ? " (chat gone)" : "");
    const title = document.createElement("span");
    title.className = "title";
    title.textContent = titles[i];
    const btn = document.createElement("button");
    btn.className = "focus";
    btn.textContent = "Focus";
    btn.disabled = r.tabId === selId;
    btn.addEventListener("click", async () => {
      const resp = await chrome.runtime.sendMessage({ type: "ycode-live:focus", tabId: r.tabId });
      if (resp && !resp.ok) routeTextEl.textContent = resp.error || "could not focus the driven tab";
    });
    for (const c of [sw, name, title, btn]) row.appendChild(c);
    routeListEl.appendChild(row);
  });
}

async function renderRoute(resp) {
  const routes = (resp && resp.routes) || [];
  const sel = routes.length ? await currentTab() : null;
  const route = routes.find((r) => sel && r.tabId === sel.id) || null;
  activeRoute = route && !route.stale ? route : null;
  routeEl.className = !routes.length ? "" : route ? (route.stale ? "stale" : "driven") : "other";
  if (!routes.length) routeTextEl.textContent = "";
  else if (route && route.stale) routeTextEl.textContent = `Bashy route stale: ${route.agent}'s chat is gone. Type a recipient below.`;
  else if (route) routeTextEl.textContent = `This tab is driven by Bashy: ${route.agent}. Notes go to its chat.`;
  else routeTextEl.textContent = `Bashy agents drive ${routes.length} tab${routes.length === 1 ? "" : "s"}; the tab you selected is not driven by Bashy.`;
  await renderRows(routes, sel ? sel.id : 0);
  shapeToEl.disabled = !!activeRoute || !!shapeWhoEl.value;
}

async function refreshStatus() {
  const resp = await chrome.runtime.sendMessage({ type: "ycode-live:status" });
  if (resp && resp.worker !== chrome.runtime.getManifest().version) {
    // An older worker is still running beside these files (Chrome keeps
    // it until the copy reloads): reload, so the current one connects.
    chrome.runtime.reload();
    return;
  }
  await renderRoute(resp);
  if (resp && resp.connected) {
    // The hub numbers this browser's profiles; say which this one is, so
    // the human can tell an agent how to reach it.
    const flags = resp.profile ? ` as ${resp.browser} profile ${resp.profile} (bashy browser --browser ${resp.browser}${resp.profile > 1 ? " --profile " + resp.profile : ""})` : "";
    setStatus("connected", `connected on port ${resp.port}${flags}`);
  } else if (resp && resp.busy) {
    setStatus("disconnected", `waiting: ${resp.busy}`);
  } else {
    setStatus("disconnected", "disconnected");
  }
}

connectBtn.addEventListener("click", async () => {
  const port = parseInt(portEl.value, 10) || DEFAULT_HUB_PORT;
  await chrome.storage.local.set({ port });
  const { portSetByUser } = await chrome.storage.local.get("portSetByUser");
  const tabs = await chrome.tabs.query({ active: true, currentWindow: true });
  const tabId = tabs.length > 0 ? tabs[0].id : null;
  setStatus("connecting", `connecting to 127.0.0.1:${port}...`);
  // A port the user never typed is sent as 0: the worker then also tries
  // this browser's own port, for a hub older than the shared one.
  await chrome.runtime.sendMessage({ type: "ycode-live:connect", port: portSetByUser ? port : 0, tabId });
  setTimeout(refreshStatus, 600);
});

disconnectBtn.addEventListener("click", async () => {
  await chrome.runtime.sendMessage({ type: "ycode-live:disconnect" });
  refreshStatus();
});

refreshStatus();

// --- Shape: send the current tab, with a note, to an agent ----------
//
// The hub decides who receives it: the agent named in To, or with To
// empty the latest live chat session, else the operator's own inbox. The
// status line says which. The note and the hub's answer are plain text
// end to end: read from .value, shown with textContent, never as markup.

const shapeToEl = document.getElementById("shape-to");
const shapeNoteEl = document.getElementById("shape-note");
const shapeBtn = document.getElementById("shape-send");
const shapeStatusEl = document.getElementById("shape-status");
const shapeWhoEl = document.getElementById("shape-who");
const shapeRequestsEl = document.getElementById("shape-requests");

// --- who shapes this: the picker -------------------------------------
//
// The hub lists who the human may ask: their own connected assistants, the
// agents of this host, the agents the owner published. The list is the
// hub's data; nothing here names an agent. A picked agent is not sent the
// tab directly: the press becomes a shape request that agent claims, and
// the rows below show what became of each request (waiting, claimed, a
// candidate to approve, or expired because nobody claimed it).
const WHO_GROUPS = { assistant: "My assistants", fleet: "My agents on this host", owner: "The owner's agents" };
const REQUEST_TEXT = {
  open: (r) => `waiting for ${r.address} to claim it`,
  claimed: (r) => `${r.address} claimed it and is shaping`,
  candidate: (r) => `${r.address} posted candidate ${r.candidate}${r.summary ? ": " + r.summary : ""}`,
  approved: (r) => `you approved candidate ${r.candidate}`,
  denied: (r) => `you turned down candidate ${r.candidate}`,
  expired: (r) => `expired: ${r.address} did not claim it in time; nothing was shaped`,
};

function option(value, label) {
  const o = document.createElement("option");
  o.value = value;
  o.textContent = label;
  return o;
}

function renderWho(choices) {
  const keep = shapeWhoEl.value;
  shapeWhoEl.replaceChildren();
  shapeWhoEl.appendChild(option("", "A chat session (name it below, or the latest one)"));
  for (const c of choices) {
    shapeWhoEl.appendChild(option(c.id, `${WHO_GROUPS[c.group] || c.group}: ${c.label} (${c.address})`));
  }
  shapeWhoEl.value = choices.some((c) => c.id === keep) ? keep : "";
  shapeToEl.disabled = !!activeRoute || !!shapeWhoEl.value;
}

function renderRequests(requests) {
  shapeRequestsEl.replaceChildren();
  // Newest first, and only the few a popup has room for.
  for (const r of requests.slice(-5).reverse()) {
    const to = r.to || {};
    r.address = "@" + (to.agent || (to.client ? `${to.member}.${to.client}` : to.member));
    const row = document.createElement("div");
    row.className = "request " + r.state;
    row.setAttribute("data-request", r.id);
    row.setAttribute("data-state", r.state);
    const text = document.createElement("span");
    text.className = "text";
    text.textContent = (REQUEST_TEXT[r.state] || (() => r.state))(r);
    row.appendChild(text);
    if (r.launch) {
      // "Open in my assistant": the hub said where this assistant's UI
      // opens. It opens beside the tab (split view where Chrome has it),
      // with a short message naming the room and the request: in the
      // address where the hub says the UI takes one, on the clipboard
      // otherwise. Nothing is sent there: the human presses send.
      const b = document.createElement("button");
      b.className = "open";
      b.textContent = "Open in my assistant";
      b.addEventListener("click", async () => {
        let note = r.launch.hint;
        if (!r.launch.prefilled) {
          // Copy first: the popup closes when the new tab takes the focus.
          try { await navigator.clipboard.writeText(r.launch.text); }
          catch (_) { note = "Copy this into your assistant and press send: " + r.launch.text; }
        }
        setShapeStatus("sent", note);
        const tab = await currentTab();
        const resp = await chrome.runtime.sendMessage({ type: "ycode-live:open-assistant", url: r.launch.url, tabId: tab && tab.id });
        if (resp && !resp.ok) setShapeStatus("error", resp.error || "the assistant could not be opened");
      });
      row.appendChild(b);
    }
    if (r.state === "candidate") {
      for (const [label, op] of [["Approve", "approve"], ["Turn down", "deny"]]) {
        const b = document.createElement("button");
        b.className = op;
        b.textContent = label;
        b.addEventListener("click", async () => {
          const resp = await chrome.runtime.sendMessage({ type: "ycode-live:shape-handoff", op, id: r.id });
          if (resp && !resp.ok) setShapeStatus("error", resp.error || "the decision was not recorded");
          await refreshHandoff();
        });
        row.appendChild(b);
      }
    }
    shapeRequestsEl.appendChild(row);
  }
}

async function refreshHandoff() {
  let resp;
  try {
    resp = await chrome.runtime.sendMessage({ type: "ycode-live:shape-handoff", op: "agents" });
  } catch (_) {
    return;
  }
  if (!resp || !resp.ok) return;
  renderWho(resp.choices || []);
  renderRequests(resp.requests || []);
}

shapeWhoEl.addEventListener("change", () => {
  shapeToEl.disabled = !!activeRoute || !!shapeWhoEl.value;
});
renderWho([]);
refreshHandoff();
setInterval(refreshHandoff, 5000);

chrome.storage.local.get(["shapeTo"], ({ shapeTo }) => {
  if (typeof shapeTo === "string") shapeToEl.value = shapeTo;
});
shapeToEl.addEventListener("change", () => {
  chrome.storage.local.set({ shapeTo: shapeToEl.value.trim() });
});

function setShapeStatus(cls, text) {
  shapeStatusEl.className = cls;
  shapeStatusEl.textContent = text;
}

// currentTab is the tab the human is looking at. The popped-out panel is
// a window of its own, so there it is the active tab of the last normal
// browser window.
async function currentTab() {
  if (isWindowed) {
    const win = await chrome.windows.getLastFocused({ populate: true, windowTypes: ["normal"] });
    return ((win && win.tabs) || []).find((t) => t.active) || null;
  }
  const tabs = await chrome.tabs.query({ active: true, currentWindow: true });
  return tabs.length > 0 ? tabs[0] : null;
}

shapeBtn.addEventListener("click", async () => {
  shapeBtn.disabled = true;
  setShapeStatus("", "sending...");
  try {
    const tab = await currentTab();
    if (!tab || typeof tab.id !== "number") {
      setShapeStatus("error", "no current tab to send");
      return;
    }
    await renderRoute(await chrome.runtime.sendMessage({ type: "ycode-live:status" }));
    const who = shapeWhoEl.value;
    const to = who ? "" : shapeToEl.value.trim();
    if (!who) chrome.storage.local.set({ shapeTo: to });
    const resp = await chrome.runtime.sendMessage({
      type: "ycode-live:shape",
      tab: { id: tab.id, url: tab.url || "", title: tab.title || "" },
      note: shapeNoteEl.value,
      to,
      ...(who ? { who } : activeRoute ? { useRoute: true } : {}),
    });
    if (resp && resp.ok) {
      setShapeStatus("sent", resp.status || "sent");
      // A note the hub had to cut stays in the box, so the rest can follow.
      if (!resp.truncated) shapeNoteEl.value = "";
    } else {
      setShapeStatus("error", (resp && resp.error) || "not sent");
    }
  } catch (e) {
    setShapeStatus("error", "not sent: " + String(e.message || e));
  } finally {
    await renderRoute(await chrome.runtime.sendMessage({ type: "ycode-live:status" }));
    await refreshHandoff();
    shapeBtn.disabled = false;
  }
});

// --- debug log panel ------------------------------------------------

function fmtTime(ts) {
  const d = new Date(ts);
  const hh = String(d.getHours()).padStart(2, "0");
  const mm = String(d.getMinutes()).padStart(2, "0");
  const ss = String(d.getSeconds()).padStart(2, "0");
  return `${hh}:${mm}:${ss}`;
}

function renderRow(entry) {
  const row = document.createElement("div");
  row.className = "row " + (entry.ok ? "ok" : "err");
  const head = document.createElement("div");
  head.className = "head";

  const mark = document.createElement("span");
  mark.className = "mark";
  mark.textContent = entry.ok ? "✓" : "✗";

  const method = document.createElement("span");
  method.className = "method";
  method.textContent = `${fmtTime(entry.startedAt)}  ${entry.method}`;

  const dur = document.createElement("span");
  dur.className = "dur";
  dur.textContent = `${entry.durationMs}ms`;

  head.append(mark, method, dur);

  const body = document.createElement("div");
  body.className = "body";
  const tail = entry.error
    ? `<span class="label">error</span> ${escapeHtml(entry.error)}`
    : `<span class="label">result</span> ${escapeHtml(entry.resultPreview)}`;
  body.innerHTML = `<span class="label">params</span> ${escapeHtml(entry.paramsPreview)}\n${tail}`;

  row.append(head, body);
  row.addEventListener("click", () => row.classList.toggle("open"));
  return row;
}

function escapeHtml(s) {
  return String(s)
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;");
}

function renderAll(entries) {
  debugListEl.replaceChildren();
  for (const e of entries) prependRow(e);
}

function prependRow(entry) {
  const row = renderRow(entry);
  debugListEl.prepend(row);
  // Cap DOM to avoid unbounded growth if the popup stays open.
  while (debugListEl.children.length > 100) {
    debugListEl.removeChild(debugListEl.lastChild);
  }
}

const logPort = chrome.runtime.connect({ name: "ycode-live:log-stream" });
logPort.onMessage.addListener((msg) => {
  if (!msg) return;
  if (msg.kind === "snapshot") {
    mirrorEl.checked = !!msg.mirror;
    renderAll(msg.entries || []);
  } else if (msg.kind === "entry") {
    prependRow(msg.entry);
  } else if (msg.kind === "mirror") {
    mirrorEl.checked = !!msg.mirror;
  }
});

mirrorEl.addEventListener("change", () => {
  logPort.postMessage({ type: "mirror", value: mirrorEl.checked });
});

clearEl.addEventListener("click", () => {
  logPort.postMessage({ type: "clear" });
});

popoutEl.addEventListener("click", async () => {
  await chrome.windows.create({
    url: chrome.runtime.getURL("popup.html?windowed=1"),
    type: "popup",
    width: 560,
    height: 720,
  });
  window.close();
});
