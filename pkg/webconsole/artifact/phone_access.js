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
const PAIR_SCOPE_SENSITIVE = { terminal: "a full shell as your OS user", files: "read your files" };

function pairScopeNames() {
  // Offer what this console actually serves, in launcher order, so the list
  // cannot drift from the panels or promise one that is not mounted.
  const names = apps.map((a) => String(a.name || "").toLowerCase()).filter(Boolean);
  const offered = names.length ? names : PAIR_SCOPE_DEFAULT.slice();
  if (today && !offered.includes("today")) offered.unshift("today");
  return offered;
}

function buildPairScope() {
  const host = document.getElementById("pair-scope");
  if (!host) return;
  const rows = pairScopeNames().map((name) => {
    const row = document.createElement("label");
    row.className = "row pair-scope-row";
    const span = document.createElement("span");
    span.textContent = name;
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
    cb.checked = PAIR_SCOPE_DEFAULT.includes(name) || (today && name === "today");
    if (today && name === "today") cb.disabled = true;
    row.append(span, cb);
    return row;
  });
  const head = document.createElement("p");
  head.className = "hint";
  head.textContent = "What this phone may reach:";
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

const pairButton = () => document.getElementById("pair-btn");
const pairRefresh = () => document.getElementById("pair-refresh");
const pairPanel = () => document.getElementById("pair-panel");

function resetPairing() {
  const p = pairPanel(); if (p) { p.hidden = true; p.replaceChildren(); }
  const r = pairRefresh(); if (r) r.hidden = true;
}

let updateID = 0;
async function managePhones(change) {
  const actions = document.getElementById("phone-actions");
  const token = ++updateID;
  const note = pairNote("Checking phone access…");
  actions.replaceChildren(note);
  pairButton().disabled = true;
  resetPairing();
  function action(id, text, change) {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = "btn";
    if (id) btn.id = id;
    btn.textContent = text;
    btn.onclick = () => managePhones(change);
    return btn;
  }
  try {
    const res = await fetch(url("api/phone"), change ? {
      method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify(change)
    } : {cache:"no-store"});
    const state = await res.json();
    if (token !== updateID) return;
    if (state.sign_in_required) {
      const sign = document.createElement("a");
      sign.id = "phone-login";
      sign.href = url("login?next=" + encodeURIComponent(today ? "/today/#phone" : "/#phone"));
      sign.textContent = "Sign in to manage phone access";
      actions.replaceChildren(sign);
      return;
    }
    if (!Array.isArray(state.devices)) throw Error();
    actions.replaceChildren();
    if (state.error) actions.append(pairNote(state.error));
    if (state.devices.length) {
      actions.append(pairNote(state.enabled ? "Paired phones" : "Allowing phones restores access for these devices."));
      for (const device of state.devices) {
        const row = document.createElement("div");
        row.className = "row";
        const expires = new Date(device.expires);
        const until = expires.getFullYear() > new Date().getFullYear()+50 ? "until removed" : "until "+expires.toLocaleString();
        const label = document.createElement("span");
        label.textContent = device.name + " · " + device.apps.join(", ") + " · " + until;
        const remove = action("", "Remove", {remove:device.id});
        remove.setAttribute("aria-label","Remove "+device.name);
        row.append(label,remove);
        actions.append(row);
      }
      actions.append(action("phone-clear", "Remove all", {all:true}));
    }
    if (state.enabled) {
      actions.append(pairNote(state.active ? "Phone access is on for this network." : "Ready. Show a code to connect your phone."));

      pairButton().disabled = false;
    } else {
      actions.append(pairNote("Use only on your trusted home network. This connection uses HTTP without encryption."));
      if (state.review) actions.append(action("phone-allow","Allow phones on my home network",{enabled:true,review:state.review}));
    }
    if (state.remembered) actions.append(action("phone-off", "Turn off phone access", {enabled:false}));
    actions.append(action("phone-check", "Refresh phones", null));
  } catch {
    note.textContent = "Could not check phone access. Reopen this panel to try again.";
  }
}

function buildPairing(list, session) {
  apps = list || [];
  const serverPairing = !!session?.pairing;
  const b = pairButton();
  if (!b) return;
  resetPairing();
  buildPairScope();
  restorePairTTL();
  const instructions = document.getElementById("pair-instructions-host");
  if (instructions) instructions.replaceChildren(pairInstructions());
  const managed = document.getElementById("pair-section").hasAttribute("data-managed");
  b.disabled = managed || !serverPairing;
  if (managed) managePhones();
  else if (!serverPairing) document.getElementById("phone-actions").replaceChildren(pairNote("Phone access is unavailable on this console."));
  b.onclick = () => mintPairing();
  // Refresh is the RE-pairing path. A pass is single-use by design, so the code
  // on screen is spent the moment a phone redeems it — and the second device,
  // or a retry after "that code has already been used", needs a fresh one. It
  // stays hidden until there is a code to replace, so it never offers to
  // refresh nothing.
  const r = pairRefresh();
  if (r) r.onclick = () => mintPairing();
}

async function mintPairing() {
  const token = ++updateID;
  const p = pairPanel();
  p.hidden = false;
  p.replaceChildren(pairNote("Minting a one-time code…"));
  let data;
  try {
    const res = await fetch(url("api/pair"), {
      method: "POST",
      headers: { Accept: "application/json", "Content-Type": "application/json" },
      body: JSON.stringify({ scope: selectedPairScope(), ttl_hours: selectedPairTTL() }),
    });
    data = await res.json();
    if (token !== updateID) return;
  } catch (e) {
    p.replaceChildren(pairNote("Could not reach the console: " + e));
    return;
  }
  if (data && data.enabled === false) {
    p.replaceChildren(pairFailClosed(data));
    return;
  }
  if (!data || data.error) {
    p.replaceChildren(pairNote((data && data.error) || "Pairing failed."));
    return;
  }
  p.replaceChildren(pairCodes(data));
  const r = pairRefresh();
  if (r) r.hidden = false;
}

function pairFailClosed(data) {
  const box = document.createElement("div");
  box.className = "pair-closed";
  const h = document.createElement("p");
  h.className = "pair-closed-title";
  h.textContent = data.reason || "Phone access is not available on this console.";
  box.append(h);
  if (data.detail) {
    const d = document.createElement("p");
    d.className = "hint";
    d.textContent = data.detail;
    box.append(d);
  }
  return box;
}

function pairCodes(data) {
  const addrs = data.addresses || [];
  if (!addrs.length) {
    return pairNote("The console could not work out an address a phone could reach. " +
      "Check the home network connection and try again.");
  }
  const box = document.createElement("div");
  box.className = "pair-codes-wrap";

  // Two labelled codes: whichever the phone's network can resolve. The mDNS
  // name survives a DHCP lease change; the raw LAN IP is the always-works
  // fallback. Both carry the SAME single-use ticket.
  const codes = document.createElement("div");
  codes.className = "pair-codes";
  for (const a of addrs) {
    const c = document.createElement("div");
    c.className = "pair-code";
    if (a.qr) {
      const img = document.createElement("img");
      img.src = a.qr;
      img.alt = "Pairing QR code for " + a.host;
      img.className = "pair-qr";
      c.append(img);
    }
    const lab = document.createElement("div");
    lab.className = "pair-code-label"; lab.textContent = a.label;
    const host = document.createElement("div");
    host.className = "pair-code-host";
    host.textContent = a.access_url || a.host;
    c.append(lab, host);
    codes.append(c);
  }
  box.append(codes);

  const meta = document.createElement("p");
  meta.className = "hint";
  // Two clocks, and they are not the same thing: the CODE is single-use and
  // stale in about two minutes, while the DEVICE keeps access for as long as
  // the operator chose. Saying "never expires" in words matters — the server
  // stores that as a date a century out, and a reader should not have to
  // decode a year to learn there is nothing to renew.
  meta.textContent = `Scope: ${(data.scope || []).join(", ")} · code is single-use and expires in ~2 min` +
    (data.never_expires
      ? " · the phone stays paired until you revoke it"
      : data.device_ttl
        ? ` · device access lasts ${data.device_ttl}`
        : "") + ".";
  box.append(meta);

  if (data.note) {
    const n = document.createElement("p");
    n.className = "pair-warn";
    n.textContent = data.note;
    box.append(n);
  }

  return box;
}

// pairInstructions is always present in Settings, but collapsed until someone
// asks for it. Only the likely phone family is shown initially; the adjacent
// switch keeps the other instructions one click away when detection is wrong.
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
  dialog.addEventListener("close", resetPairing);
  today.onclick = async () => {
    pairButton().disabled = true;
    dialog.showModal();
    const read = path => fetch(url(path), {cache:"no-store"}).then(r => r.ok ? r.json() : null).catch(() => null);
    const [catalog, session] = await Promise.all([read("api/apps?catalog=1"),read("api/session")]);
    if (dialog.open) buildPairing(catalog?.apps, session);
  };
}
})();
