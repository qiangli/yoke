(() => {
"use strict";
const today = document.getElementById("today-phone");
const url = path => new URL(path,document.baseURI);
let apps = [];
// WHAT THE PHONE MAY REACH.
//
// A pass defaults to meet/mb/sprint, with `bashy apps pair --allow ...`
// the only way to widen it — so a phone that hit "terminal is not in the
// scope" got a refusal and no way to act on it. The choice belongs here: the
// console already required an OS login to reach this page, the chooser is the
// signed-in operator at their own keyboard, and the server validates the names
// and can only ever NARROW its own session.
//
// The shell and the filesystem stay OFF by default. Default-deny is the point:
// granting them is a decision, and a decision made by ticking a box you can
// see is a different thing from one made by a default you never read.
const PAIR_SCOPE_DEFAULT = ["meet", "mb", "sprint"];
const PAIR_SCOPE_SENSITIVE = { terminal: "run commands as you", files: "read your files" };

// Capture the browser's own install offer as soon as it fires (Android/
// Chromium), however long before Phone access is opened, so the button can
// replace the manual steps the first time the panel renders. iOS never
// fires this event, so there the manual steps stay the only path.
let deferredInstall = null, onInstallOffer = null;
window.addEventListener("beforeinstallprompt", (e) => {
  e.preventDefault();
  deferredInstall = e;
  onInstallOffer?.();
});
window.addEventListener("appinstalled", () => {
  deferredInstall = null;
  onInstallOffer?.();
});

function pairScopeNames() {
  // Offer what this console actually serves, in launcher order, so the list
  // cannot drift from the panels or promise one that is not mounted.
  const names = apps.map((a) => String(a.name || "").toLowerCase()).filter(Boolean);
  const offered = names.length ? names : PAIR_SCOPE_DEFAULT.slice();
  if (today && !offered.includes("today")) offered.unshift("today");
  return offered;
}

function pairScopeLabel(name) {
  if (name === "today") return "Brief";
  if (name === "today:terminal") return "Brief Terminal";
  return name === "team" ? "Team" : name;
}

function buildPairScope() {
  const host = document.getElementById("pair-scope");
  if (!host) return;
  const rows = pairScopeNames().map((name) => {
    const row = document.createElement("label");
    row.className = "row pair-scope-row";
    const span = document.createElement("span");
    span.textContent = pairScopeLabel(name);
    const warn = PAIR_SCOPE_SENSITIVE[name];
    if (warn) {
      const note = document.createElement("small");
      note.className = "pair-scope-warn";
      note.textContent = " — " + warn;
      span.append(note);
    }
    const cb = document.createElement("input");
    cb.type = "checkbox";
    cb.className = "pair-scope-box";
    cb.value = name;
    cb.checked = PAIR_SCOPE_DEFAULT.includes(name) || (today && (name === "today" || name === "team"));
    if (today && name === "today") cb.disabled = true;

    row.append(span, cb);
    return row;
  });
  const head = document.createElement("p");
  head.className = "hint";
  head.textContent = "Apps on this phone";
  host.replaceChildren(head, ...rows);
}

// PAIR_TTL_KEY remembers the operator's last choice, per browser. It is a
// convenience, not state the console depends on: a missing or unreadable value
// falls back to the marked-up default, which is the same 24 hours the server
// applies when no choice is sent at all.
const PAIR_TTL_KEY = "bashy.apps.pairTTL";

function selectedPairTTL() {
  const sel = document.getElementById("pair-ttl");
  if (!sel) return undefined; // no control on this page: let the server decide
  const hours = Number(sel.value);
  if (!Number.isFinite(hours) || hours < 0) return undefined;
  try {
    localStorage.setItem(PAIR_TTL_KEY, String(hours));
  } catch (_) {}
  // 0 is a real answer here — it is how the operator spells "never expires" —
  // so it must survive as a number rather than being coalesced away.
  return hours;
}

function restorePairTTL() {
  const sel = document.getElementById("pair-ttl");
  if (!sel) return;
  try {
    const saved = localStorage.getItem(PAIR_TTL_KEY);
    if (saved !== null && [...sel.options].some((o) => o.value === saved)) {
      sel.value = saved;
    }
  } catch (_) {}
}

function selectedPairScope() {
  const boxes = [...document.querySelectorAll(".pair-scope-box")];
  const on = boxes.filter((b) => b.checked).map((b) => b.value);
  // An empty selection is not "everything" — the server would read it as
  // absent and fall back to the default, so say what will happen instead of
  // minting something the operator did not choose.
  return on.length ? on : PAIR_SCOPE_DEFAULT.slice();
}

const byID = id => document.getElementById(id);
// Keep only the identifier across closes. Reopening can then replace
// this tab's prior code without affecting a code issued in another tab.
let activePanel, lastTicket;
function resetPairing() {
  if (!activePanel) return;
  activePanel.abort();
  activePanel = null;
  byID("pair-panel").replaceChildren();
  byID("pair-panel").hidden = true;
  for (const id of ["phone-actions","phone-devices","phone-stop"]) byID(id).replaceChildren();
}

function action(id, text, click, style = "btn") {
  const button = document.createElement("button");
  button.type = "button";
  button.className = style;
  button.textContent = text;
  if (id) button.id = id;
  button.onclick = click;
  return button;
}

function buildPairing(list, session) {
  const section = byID("pair-section");
  // Settings also rebuilds on theme and background changes.
  if (!section || activePanel) return;
  apps = list || [];
  buildPairScope();
  restorePairTTL();
  byID("pair-instructions-host").replaceChildren(installAffordance());
  const managed = section.hasAttribute("data-managed");
  const actions = byID("phone-actions"), devices = byID("phone-devices"), stop = byID("phone-stop");
  const panel = byID("pair-panel"), choices = byID("phone-choices");
  const show = byID("pair-btn"), renew = byID("pair-refresh");
  choices.open = false;
  show.hidden = renew.hidden = true;
  activePanel = new AbortController();
  const {signal} = activePanel;
  let state, code, timer, lockedUntil, version = 0, busy = false, changed = false;
  signal.onabort = () => clearInterval(timer);

  async function request(path, body) {
    const response = await fetch(url(path), {
      signal, cache:"no-store",
      ...(body ? {method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify(body)} : {})
    });
    const data = await response.json();
    if (signal.aborted) throw new Error();
    return data;
  }

  function transition() {
    clearInterval(timer);
    version++;
    lockedUntil = performance.now() + 1000;
    panel.replaceChildren();
    panel.hidden = true;
    show.hidden = renew.hidden = true;
    actions.replaceChildren();
  }

  const warning = "This phone can watch Terminal, type commands and answer permission questions. Use HTTP only on a trusted network.";
  function renderDevices() {
    devices.replaceChildren();
    stop.replaceChildren();
    if (typeof state.terminal === "boolean") {
      const toggle = action("phone-terminal", "Terminal on phones", () => manage({terminal:!state.terminal}));
      toggle.setAttribute("role", "switch");
      toggle.setAttribute("aria-checked", String(state.terminal));
      toggle.textContent += state.terminal ? " · On" : " · Off";
      devices.append(toggle);
      if (!state.enabled) devices.append(pairNote(warning));
      if (state.terminal_error) devices.append(pairNote(state.terminal_error));
    }
    if (state.devices.length) {
      const host = state.enabled ? devices : actions;
      host.append(pairNote(state.enabled ? "Paired phones" : "These phones will have access again."));
      for (const device of state.devices) {
        const row = document.createElement("div");
        row.className = "row";
        const expires = new Date(device.expires);
        const until = expires.getFullYear() > new Date().getFullYear()+50 ? "until removed" : "until "+expires.toLocaleString();
        const label = document.createElement("span");
        const apps = device.apps.map(pairScopeLabel);
        label.textContent = device.name + " · " + apps.join(", ") + " · " + until;
        const remove = action("", "Remove", () => manage({remove:device.id}));
        remove.setAttribute("aria-label","Remove "+device.name);
        row.append(label);
        if (device.apps.includes("today") && typeof state.terminal === "boolean") {
          const grant = !device.apps.includes("today:terminal");
          row.append(action("", grant ? "Allow Terminal" : "Remove Terminal", () => {
            const last = new Date(device.last_seen);
            const when = last.getFullYear() > 1 ? last.toLocaleString() : "never";
            if (grant && !confirm("Allow Terminal for " + device.name + "? Last used " + when + ". " + warning)) return;
            manage({device:device.id, terminal:grant});
          }));
        }
        row.append(remove);
        host.append(row);
      }
      host.append(action("phone-clear", "Remove all", () => manage({all:true})));
    }
    if (state.remembered) stop.append(action("phone-off", "Turn off phone access", () => {
      if (performance.now() >= lockedUntil) manage({enabled:false});
    }, "phone-link"));
  }

  function connected(device) {
    transition();
    code = null;
    if (lastTicket === device.ticket_id) lastTicket = null;
    actions.append(pairNote(device.name + " is connected"),
      action("phone-add", "Add another phone", mint, "btn primary"));
    renderDevices();
  }

  function displayStatus(status, change) {
    transition();
    state = status;
    choices.hidden = false;
    if (state.sign_in_required) {
      choices.hidden = true;
      devices.replaceChildren();
      stop.replaceChildren();
      const sign = document.createElement("a");
      sign.id = "phone-login";
      sign.href = url("login?next=" + encodeURIComponent(today ? "/today/#phone" : "/#phone"));
      sign.textContent = "Sign in to manage phone access";
      actions.append(sign);
      return;
    }
    if (!Array.isArray(state.devices)) throw new Error();
    if (!state.enabled) {
      code = lastTicket = null;
      actions.append(pairNote("Open " + (today ? "Brief" : "bashy") +
        " on your phone, on your home Wi-Fi. The connection is not encrypted, so do not use it on public Wi-Fi."));
      renderDevices();
      if (state.error) actions.append(pairNote(state.error));
      if (state.review) actions.append(action("phone-allow", "Allow and show the code",
        () => manage({enabled:true,review:state.review}), "btn primary"));
      else actions.append(action("phone-check","Check again",() => manage()));
      return;
    }
    renderDevices();
    if (state.error) {
      actions.append(pairNote(state.error),action("phone-check","Check again",() => manage()));
      return;
    }
    if (change?.terminal !== undefined) {
      actions.append(action("phone-add", "Show a code", mint, "btn primary"));
      return;
    }
    if (!change?.enabled && state.devices.length) return connected(state.devices.at(-1));
    if (change?.remove || change?.all) {
      code = null;
      actions.append(pairNote("No phones connected."), action("phone-add", "Add another phone", mint, "btn primary"));
      return;
    }
    mint();
  }

  async function manage(change) {
    if (signal.aborted || busy) return;
    busy = true;
    transition();
    stop.replaceChildren();
    devices.replaceChildren();
    actions.append(pairNote(change ? "Updating phone access…" : "Checking phone access…"));
    try {
      const status = await request("api/phone",change);
      busy = false;
      displayStatus(status,change);
    } catch {
      busy = false;
      if (!signal.aborted) actions.replaceChildren(pairNote("Could not check phone access."),
        action("phone-check","Try again",() => manage()));
    }
  }

  function displayCode(data) {
    transition();
    code = data;
    const addresses = data.addresses?.filter(a => a.qr) || [];
    if (!addresses.length) throw new Error();
    const image = document.createElement("img");
    image.className = "pair-qr";
    const title = document.createElement("strong");
    title.textContent = "Scan with your phone's camera";
    const time = document.createElement("div");
    time.id = "phone-time";
    const alternate = action("phone-alternate", "", () => select(1-index), "phone-link");
    function select(i) {
      index = i;
      image.src = addresses[i].qr;
      image.alt = "Pairing QR code for " + addresses[i].host;
      alternate.textContent = i === 0 ? "Does not open? Use the other code" : "Use the first code";
    }
    let index = 0;
    select(0);
    panel.hidden = false;
    panel.replaceChildren(title,image,time);
    if (data.scope?.includes("today:terminal")) panel.insertBefore(pairNote(warning), image);
    if (data.scope?.includes("sprint")) panel.insertBefore(pairNote("This phone can answer requests in your name. If you lose it, remove it here."), image);
    if (data.scope?.includes("team:write")) {
      const notice = pairNote("This phone can read, write to, add, start and stop your agents.");
      panel.insertBefore(notice, image);
    }
    if (addresses.length > 1) panel.append(alternate);
    if (!managed) renew.hidden = false;
    const end = Date.parse(data.expires), current = version;
    let checking = false, pollAt = 0;
    async function tick() {
      const left = Math.max(0, Math.ceil((end-Date.now())/1000));
      time.textContent = "Time left " + Math.floor(left/60) + ":" + String(left%60).padStart(2,"0");
      if (!left) {
        // A phone may have scanned between the last poll and expiry.
        // Hide the code immediately, then check once before offering another.
        panel.hidden = true;
      }
      if (checking || (left && (!managed || Date.now() < pollAt || document.hidden))) return;
      checking = true;
      pollAt = Date.now()+2000;
      try {
        if (!managed) return;
        const status = await request("api/phone?watch=1");
        if (current !== version) return;
        if (!status.enabled) return displayStatus(status);
        const phone = status.devices.find(d => d.ticket_id === data.ticket_id);
        if (phone) {
          state = status;
          connected(phone);
        }
      } catch {
        // Keep the countdown running through a transient read failure.
      } finally {
        checking = false;
        if (!left && current === version && !signal.aborted) {
          transition();
          code = null;
          actions.append(pairNote("This code has expired."));
          renew.hidden = false;
        }
      }
    }
    timer = setInterval(tick, 500);
    tick();
  }

  async function mint() {
    if (busy || signal.aborted) return;
    busy = true;
    transition();
    actions.append(pairNote("Preparing the code…"));
    try {
      // Serialize changes so a slow reply cannot put an earlier choice back.
      do {
        changed = false;
        const previous = lastTicket;
        const body = {scope:selectedPairScope(), ttl_hours:selectedPairTTL()};
        if (managed && previous) body.replace_ticket_id = previous;
        const data = await request("api/pair",body);
        if (data.error || !data.ticket_id) {
          actions.replaceChildren(pairNote(data.error || "Could not make a code."));
          renew.hidden = false;
          return;
        }
        code = data;
        lastTicket = data.ticket_id;
        if (managed && previous) {
          const status = await request("api/phone?watch=1");
          if (!status.enabled) return displayStatus(status);
          const phone = status.devices.find(d => d.ticket_id === previous);
          state = status;
          if (phone) return connected(phone);
        }
      } while (changed);
      displayCode(code);
    } catch {
      if (!signal.aborted) {
        actions.replaceChildren(pairNote("Could not make a code. Check the home network and try again."));
        renew.hidden = false;
      }
    } finally {
      busy = false;
    }
  }

  choices.onchange = () => {
    if (!managed || !state?.enabled) return;
    if (busy) changed = true;
    else if (code || !renew.hidden) mint();
  };
  show.onclick = renew.onclick = mint;
  if (managed) manage();
  else if (session?.pairing) show.hidden = false;
  else actions.append(pairNote("Phone access is unavailable here."));
}

// pairInstructions is always present in Settings, but collapsed until someone
// asks for it. Only the likely phone family is shown initially; the adjacent
// switch keeps the other instructions one click away when detection is wrong.
// installAffordance shows the one path that applies: the browser's own
// Install button when it has offered one, else the existing manual Add to
// Home Screen steps. Never both at once, and it swaps itself the moment the
// browser's offer arrives or is used, without the panel being reopened.
function installAffordance() {
  const host = document.createElement("div");
  const render = () => {
    host.replaceChildren(deferredInstall ? installButton() : pairInstructions());
  };
  onInstallOffer = render;
  render();
  return host;
}

function installButton() {
  return action("install-btn", "Install", async () => {
    const offer = deferredInstall;
    if (!offer) return;
    deferredInstall = null;
    offer.prompt();
    try { await offer.userChoice; } catch { /* dismissed or unsupported */ }
    onInstallOffer?.();
  }, "btn primary");
}

function pairInstructions() {
  const disclosure = document.createElement("details");
  disclosure.className = "pair-instructions";
  const summary = document.createElement("summary");
  summary.textContent = "Add to home screen";
  const body = document.createElement("div");
  body.className = "pair-instructions-body";
  disclosure.append(summary, body);

  const ios = instructionBlock("iPhone / iPad (Safari)", [
    "Tap the Share button (a square with an up arrow)",
    "Scroll down and tap “Add to Home Screen”",
    "Tap “Add”",
  ]);
  const android = instructionBlock("Android (Chrome)", [
    "Tap the ⋮ menu (three dots, top right)",
    "Tap “Add to Home screen” / “Install app”",
    "Tap “Add”",
  ]);
  ios.classList.add("pair-os");
  android.classList.add("pair-os");

  const platform = `${navigator.userAgentData?.platform || ""} ${navigator.platform || ""} ${navigator.userAgent || ""}`;
  let selected = /Android|Linux|Win/i.test(platform) ? "android" : "ios";
  const switcher = document.createElement("button");
  switcher.type = "button";
  switcher.className = "pair-os-switch";
  const renderOS = () => {
    const current = selected === "ios" ? ios : android;
    const otherName = selected === "ios" ? "Android" : "iPhone / iPad";
    switcher.textContent = `Show ${otherName} instructions`;
    switcher.setAttribute("aria-label", switcher.textContent);
    body.replaceChildren(current, switcher);
  };
  switcher.addEventListener("click", () => {
    selected = selected === "ios" ? "android" : "ios";
    renderOS();
  });
  renderOS();
  return disclosure;
}

function instructionBlock(title, steps) {
  const d = document.createElement("div");
  const t = document.createElement("p");
  t.className = "pair-os-title"; t.textContent = title;
  const ol = document.createElement("ol");
  for (const s of steps) { const li = document.createElement("li"); li.textContent = s; ol.append(li); }
  d.append(t, ol);
  return d;
}

function pairNote(text) {
  const p = document.createElement("p");
  p.className = "hint"; p.textContent = text;
  return p;
}

window.addEventListener("load", () => {
  if (location.hash !== "#phone") return;
  history.replaceState(null, "", location.pathname);
  (today || document.getElementById("settings-btn"))?.click();
  if (!today) document.getElementById("pair-section")?.scrollIntoView({block:"start"});
});
window.phoneAccess = {open:buildPairing, reset:resetPairing, selectedPairScope};
if (today) {
  const dialog = document.getElementById("settings");
  dialog.addEventListener("close", () => { if (!dialog.open) resetPairing(); });
  today.onclick = async () => {
    resetPairing();
    byID("phone-actions").textContent = "Checking phone access…";
    dialog.showModal();
    const read = path => fetch(url(path), {cache:"no-store"}).then(r => r.ok ? r.json() : null).catch(() => null);
    const [catalog, session] = await Promise.all([read("api/apps?catalog=1"),read("api/session")]);
    if (dialog.open) buildPairing(catalog?.apps, session);
  };
}
})();
